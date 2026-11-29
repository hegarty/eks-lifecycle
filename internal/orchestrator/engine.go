// Package orchestrator is the up/down/resume engine: it walks the graph
// computed by internal/tgraph and drives it through the executor interfaces
// below. It has no laptop-specific paths and no direct dependency on
// internal/runx, internal/terragrunt, internal/k8s, or internal/awscli —
// those are wired in by cmd/eks-lifecycle via the interfaces here — so the
// same engine is what a future non-laptop runner would reuse.
//
// Confirmation is deliberately NOT handled here: the caller (cmd layer)
// decides how to gate a destructive operation (interactive prompt, --yes,
// --non-interactive --confirm=TOKEN) and passes in Confirmed only once that
// gate has already passed. The engine's only enforcement is refusing to run
// a destructive operation at all without it.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/history"
	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

var (
	ErrConfirmationRequired = errors.New("destructive operation requires confirmation")
	ErrAlreadyRunning       = errors.New("another lifecycle operation is already running")
)

// PlanOutcome is the executor-agnostic result of planning one unit.
type PlanOutcome struct {
	HasChanges bool
	PlanFile   string
}

// UnitExecutor drives one Terragrunt unit. Implementations own the mapping
// from unit ID to working directory and plan-file location.
type UnitExecutor interface {
	Plan(ctx context.Context, unitID string, destroy bool) (PlanOutcome, error)
	Apply(ctx context.Context, unitID string, outcome PlanOutcome) error
}

// ManifestExecutor drives one kubectl-applied manifest step.
type ManifestExecutor interface {
	Apply(ctx context.Context, manifestID string) error
	Delete(ctx context.Context, manifestID string) error
}

// AppExecutor drives one application's deploy/readiness/teardown.
type AppExecutor interface {
	Deployable(appID string) bool
	Deploy(ctx context.Context, appID string) error
	CheckReady(ctx context.Context, appID string) error
	Teardown(ctx context.Context, appID string) error
}

// Locker guards against two lifecycle operations running concurrently on
// this machine. See internal/lock's doc comment for what this does and does
// not protect against.
type Locker interface {
	Acquire(meta lock.Meta) (release func() error, err error)
}

// HistoryStore is an append-only, non-authoritative record of what this
// process attempted — see internal/history's doc comment.
type HistoryStore interface {
	Append(rec history.Record) error
}

// RetryPolicy bounds retries to a narrow, classified set of transient
// failures — lock contention and real configuration/plan errors are never
// retried.
type RetryPolicy struct {
	MaxAttempts int
	Backoff     func(attempt int) time.Duration
	Retryable   func(err error) bool
}

func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts: 3,
		Backoff:     func(attempt int) time.Duration { return time.Duration(attempt) * 10 * time.Second }, // AWS eventual consistency is seconds, not milliseconds
		Retryable:   IsTransient,
	}
}

// Engine ties the graph to its executors. PostStepHooks lets the cmd layer
// attach readiness waits (cluster ACTIVE + nodes Ready after
// eks/system_node_group, Karpenter EC2 instances actually terminated after
// the karpenter manifest step is deleted) to a specific node ID without the
// engine needing to know anything about EKS/Karpenter/Kubernetes itself.
type Engine struct {
	Graph     *tgraph.Graph
	Units     UnitExecutor
	Manifests ManifestExecutor
	Apps      AppExecutor
	Locker    Locker
	History   HistoryStore
	Retry     RetryPolicy
	Logger    *slog.Logger

	// PostApplyHooks run after a node's up-direction step succeeds, keyed by
	// node ID. PostDeleteHooks run after a node's down-direction step
	// succeeds.
	PostApplyHooks  map[string]func(ctx context.Context) error
	PostDeleteHooks map[string]func(ctx context.Context) error
	// PreDeleteHooks run before a node's down-direction step (skipped on
	// dry runs) - e.g. releasing PVCs so their PVs can actually be deleted.
	PreDeleteHooks map[string]func(ctx context.Context) error

	// Parallelism bounds how many steps run at once. Independent steps (no
	// dependency path between them in the graph) run concurrently; <=1 means
	// strictly sequential, in UpOrder/DownOrder.
	Parallelism int

	Environment string // used for the lock path/meta
}

func (e *Engine) logger() *slog.Logger {
	if e.Logger != nil {
		return e.Logger
	}
	return slog.Default()
}

type UpOptions struct {
	Only   string // if set, run only this single node (debugging aid)
	From   string // if set, skip every node before this one in up order (resume)
	DryRun bool
}

type DownOptions struct {
	IncludeRetained bool
	From            string // if set, skip every node before this one in down order (resume)
	DryRun          bool
	Confirmed       bool
}

// Up walks the graph in dependency order, applying each Terragrunt unit,
// manifest step, and (where deployable) application, running independent
// steps concurrently (bounded by Parallelism). It stops launching new steps
// on the first failure — it never rolls back by destroying what already
// succeeded.
func (e *Engine) Up(ctx context.Context, opts UpOptions) error {
	release, err := e.acquireLock("up")
	if err != nil {
		return err
	}
	defer release()

	order := e.Graph.UpOrder()
	order = applyFrom(order, opts.From)
	if opts.Only != "" {
		order = []string{opts.Only}
	}

	waitsOn := func(id string) []string { return e.Graph.Node(id).DependsOn }
	step := func(ctx context.Context, id string) (bool, error) {
		return e.stepUp(ctx, e.Graph.Node(id), opts.DryRun)
	}
	hooks := e.PostApplyHooks
	if opts.DryRun {
		hooks = nil // readiness waits only make sense after a real apply
	}
	return e.runDAG(ctx, "up", order, waitsOn, step, hooks)
}

// stepUp returns skipped=true when the node was intentionally not acted on
// (a non-deployable app) — the caller records that as Skipped rather than
// Succeeded, without stepUp writing a second, conflicting history record
// itself.
func (e *Engine) stepUp(ctx context.Context, node *tgraph.Node, dryRun bool) (skipped bool, err error) {
	switch node.Kind {
	case tgraph.KindUnit:
		return false, e.runUnit(ctx, node.ID, false, dryRun)

	case tgraph.KindManifest:
		if dryRun {
			e.logger().Info("dry-run: would apply manifest", "manifest", node.ID)
			return false, nil
		}
		return false, e.withRetry(ctx, node.ID, func(ctx context.Context) error {
			return e.Manifests.Apply(ctx, node.ID)
		})

	case tgraph.KindApp:
		if !e.Apps.Deployable(node.ID) {
			e.logger().Warn("skipping application: no deploy command configured", "app", node.ID)
			return true, nil
		}
		if dryRun {
			e.logger().Info("dry-run: would deploy", "app", node.ID)
			return false, nil
		}
		if err := e.withRetry(ctx, node.ID, func(ctx context.Context) error {
			return e.Apps.Deploy(ctx, node.ID)
		}); err != nil {
			return false, err
		}
		return false, e.Apps.CheckReady(ctx, node.ID)

	default:
		return false, fmt.Errorf("unknown node kind %q for %s", node.Kind, node.ID)
	}
}

// Down walks the graph in reverse dependency order (apps and manifest steps
// first, infrastructure last, excluding retained foundations unless
// IncludeRetained), tearing each step down. It requires Confirmed — set by
// the caller after whatever confirmation gate it ran — and stops on the
// first failure, never force-unlocking or auto-retrying past a real error.
func (e *Engine) Down(ctx context.Context, opts DownOptions) error {
	if !opts.Confirmed {
		return ErrConfirmationRequired
	}

	release, err := e.acquireLock("down")
	if err != nil {
		return err
	}
	defer release()

	order := e.Graph.DownOrder(opts.IncludeRetained)
	order = applyFrom(order, opts.From)

	// Teardown is the reverse graph: a node can be torn down once everything
	// that depends on it has been.
	dependents := make(map[string][]string)
	for _, n := range e.Graph.Nodes() {
		for _, dep := range n.DependsOn {
			dependents[dep] = append(dependents[dep], n.ID)
		}
	}
	waitsOn := func(id string) []string { return dependents[id] }
	step := func(ctx context.Context, id string) (bool, error) {
		if hook, ok := e.PreDeleteHooks[id]; ok && !opts.DryRun {
			if err := hook(ctx); err != nil {
				return false, fmt.Errorf("pre-teardown step for %s: %w", id, err)
			}
		}
		return e.stepDown(ctx, e.Graph.Node(id), opts.DryRun)
	}
	hooks := e.PostDeleteHooks
	if opts.DryRun {
		hooks = nil
	}
	return e.runDAG(ctx, "down", order, waitsOn, step, hooks)
}

func (e *Engine) stepDown(ctx context.Context, node *tgraph.Node, dryRun bool) (skipped bool, err error) {
	switch node.Kind {
	case tgraph.KindUnit:
		return false, e.runUnit(ctx, node.ID, true, dryRun)

	case tgraph.KindManifest:
		if dryRun {
			e.logger().Info("dry-run: would delete manifest", "manifest", node.ID)
			return false, nil
		}
		return false, e.withRetry(ctx, node.ID, func(ctx context.Context) error {
			return e.Manifests.Delete(ctx, node.ID)
		})

	case tgraph.KindApp:
		if !e.Apps.Deployable(node.ID) {
			e.logger().Info("skipping teardown: app was never deployed", "app", node.ID)
			return true, nil
		}
		if dryRun {
			e.logger().Info("dry-run: would tear down", "app", node.ID)
			return false, nil
		}
		return false, e.withRetry(ctx, node.ID, func(ctx context.Context) error {
			return e.Apps.Teardown(ctx, node.ID)
		})

	default:
		return false, fmt.Errorf("unknown node kind %q for %s", node.Kind, node.ID)
	}
}

// runUnit plans and (unless dry-run or no changes) applies one Terragrunt
// unit. Each retry attempt RE-PLANS before applying: after a transient
// failure part-way through an apply, the saved plan is stale and Terraform
// refuses it, so retrying the same plan file could never succeed. (Seen
// live: destroying the NAT gateway's EIP raced AWS's own ENI cleanup -
// "InvalidNetworkInterfaceID.NotFound" - after the NAT itself was gone.)
func (e *Engine) runUnit(ctx context.Context, id string, destroy, dryRun bool) error {
	planning := "planning"
	if destroy {
		planning = "planning destroy"
	}
	return e.withRetry(ctx, id, func(ctx context.Context) error {
		outcome, err := e.Units.Plan(ctx, id, destroy)
		if err != nil {
			return fmt.Errorf("%s: %w", planning, err)
		}
		switch {
		case dryRun:
			e.logger().Info("dry-run: would "+map[bool]string{false: "apply", true: "destroy"}[destroy], "unit", id, "has_changes", outcome.HasChanges)
			return nil
		case !outcome.HasChanges && destroy:
			e.logger().Info("already gone", "unit", id)
			return nil
		case !outcome.HasChanges:
			e.logger().Info("no changes", "unit", id)
			return nil
		}
		return e.Units.Apply(ctx, id, outcome)
	})
}

func (e *Engine) withRetry(ctx context.Context, label string, fn func(context.Context) error) error {
	policy := e.Retry
	if policy.MaxAttempts < 1 {
		policy.MaxAttempts = 1
	}
	if policy.Retryable == nil {
		policy.Retryable = IsTransient
	}
	if policy.Backoff == nil {
		policy.Backoff = func(attempt int) time.Duration { return time.Duration(attempt) * time.Second }
	}

	var lastErr error
	for attempt := 1; attempt <= policy.MaxAttempts; attempt++ {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == policy.MaxAttempts || !policy.Retryable(err) {
			return err
		}
		e.logger().Warn("transient failure, retrying", "step", label, "attempt", attempt, "max_attempts", policy.MaxAttempts, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(policy.Backoff(attempt)):
		}
	}
	return lastErr
}

func (e *Engine) acquireLock(operation string) (func() error, error) {
	if e.Locker == nil {
		return func() error { return nil }, nil
	}
	release, err := e.Locker.Acquire(lock.Meta{Operation: operation, StartedAt: time.Now()})
	if err != nil {
		var held *lock.ErrHeld
		if errors.As(err, &held) {
			return nil, fmt.Errorf("%w: %v", ErrAlreadyRunning, err)
		}
		return nil, err
	}
	// Callers `defer release()`, which discards the error - so surface it
	// here: a lock that silently fails to release blocks every later run
	// until it goes stale.
	return func() error {
		if err := release(); err != nil {
			e.logger().Error("failed to release the lifecycle lock; later runs will be refused until it goes stale or `eks-lifecycle unlock --force` is run", "operation", operation, "error", err)
			return err
		}
		return nil
	}, nil
}

// applyFrom returns the suffix of order starting at (and including) from. An
// empty from, or a from not present in order, returns order unchanged.
func applyFrom(order []string, from string) []string {
	if from == "" {
		return order
	}
	for i, id := range order {
		if id == from {
			return order[i:]
		}
	}
	return order
}

func (e *Engine) recordRemaining(operation string, ids []string, status history.Status, detail string) {
	for _, id := range ids {
		_ = e.History.Append(history.Record{Timestamp: time.Now(), Operation: operation, NodeID: id, Status: status, Detail: detail})
	}
}
