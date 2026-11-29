package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/history"
)

// runDAG executes `order` (a valid topological linearisation of the nodes
// to run) with up to `parallelism` steps in flight at once. A node starts
// only when every node it waits on (per waitsOn) has finished successfully.
//
// Scheduling is deterministic in the sense that, among ready nodes, the one
// earliest in `order` starts first - so parallelism=1 reproduces `order`
// exactly (the historical sequential behaviour).
//
// Failure semantics match the sequential engine's "stop on first failure,
// never roll back": after the first failure no NEW step starts, but steps
// already in flight are allowed to finish (killing a terraform apply
// mid-way is worse than letting it complete). Every failure is returned,
// joined. Nodes that never started are recorded as Interrupted.
//
// The post hook for a node runs inside its worker, after the step, and the
// node only counts as finished once the hook passes - so dependents of e.g.
// the cluster unit wait for "cluster ACTIVE + kubeconfig updated", not just
// "terraform apply returned".
func (e *Engine) runDAG(
	ctx context.Context,
	operation string,
	order []string,
	waitsOn func(id string) []string,
	step func(ctx context.Context, id string) (skipped bool, err error),
	hooks map[string]func(context.Context) error,
) error {
	parallelism := e.Parallelism
	if parallelism < 1 {
		parallelism = 1
	}

	position := make(map[string]int, len(order))
	for i, id := range order {
		position[id] = i
	}

	// pending[id] = number of in-set prerequisites not yet finished;
	// unblocks[p] = in-set nodes waiting on p.
	pending := make(map[string]int, len(order))
	unblocks := make(map[string][]string, len(order))
	for _, id := range order {
		for _, dep := range waitsOn(id) {
			if _, inSet := position[dep]; !inSet {
				continue // outside this run (retained, before --from, ...): treat as satisfied
			}
			pending[id]++
			unblocks[dep] = append(unblocks[dep], id)
		}
	}

	var ready []string
	for _, id := range order {
		if pending[id] == 0 {
			ready = append(ready, id)
		}
	}

	type result struct {
		id      string
		skipped bool
		err     error
		took    time.Duration
	}
	results := make(chan result)
	started := make(map[string]bool, len(order))
	inFlight := 0
	var errs []error
	stopLaunching := false

	launch := func(id string) {
		started[id] = true
		inFlight++
		e.logger().Info("step starting", "operation", operation, "node", id, "in_flight", inFlight)
		_ = e.History.Append(history.Record{Timestamp: time.Now(), Operation: operation, NodeID: id, Status: history.Started})
		go func() {
			begin := time.Now()
			skipped, err := step(ctx, id)
			if err == nil {
				if hook, ok := hooks[id]; ok {
					if herr := hook(ctx); herr != nil {
						err = fmt.Errorf("post-step check after %s: %w", id, herr)
					}
				}
			}
			results <- result{id: id, skipped: skipped, err: err, took: time.Since(begin)}
		}()
	}

	// All bookkeeping below happens on this goroutine only; workers just
	// send results, so no locking is needed.
	for {
		if ctx.Err() != nil {
			stopLaunching = true
		}
		// Launch as many ready nodes as parallelism allows, earliest-in-order first.
		if !stopLaunching {
			sort.SliceStable(ready, func(i, j int) bool { return position[ready[i]] < position[ready[j]] })
			for len(ready) > 0 && inFlight < parallelism {
				next := ready[0]
				ready = ready[1:]
				launch(next)
			}
		}
		if inFlight == 0 {
			break
		}

		r := <-results
		inFlight--
		if r.err != nil {
			_ = e.History.Append(history.Record{Timestamp: time.Now(), Operation: operation, NodeID: r.id, Status: history.Failed, Detail: r.err.Error()})
			e.logger().Error("step failed", "operation", operation, "node", r.id, "took", r.took.Round(time.Second).String(), "error", r.err)
			errs = append(errs, fmt.Errorf("%s failed at %s: %w", operation, r.id, r.err))
			stopLaunching = true
			continue
		}
		status := history.Succeeded
		if r.skipped {
			status = history.Skipped
		}
		_ = e.History.Append(history.Record{Timestamp: time.Now(), Operation: operation, NodeID: r.id, Status: status})
		e.logger().Info("step finished", "operation", operation, "node", r.id, "took", r.took.Round(time.Second).String())
		for _, dependent := range unblocks[r.id] {
			pending[dependent]--
			if pending[dependent] == 0 {
				ready = append(ready, dependent)
			}
		}
	}

	var notStarted []string
	for _, id := range order {
		if !started[id] {
			notStarted = append(notStarted, id)
		}
	}

	if len(errs) > 0 {
		e.recordRemaining(operation, notStarted, history.Interrupted, "not started: an earlier step failed")
		return errors.Join(errs...)
	}
	if err := ctx.Err(); err != nil {
		e.recordRemaining(operation, notStarted, history.Interrupted, "cancelled before starting")
		if len(notStarted) > 0 {
			return fmt.Errorf("%s interrupted before %s: %w", operation, notStarted[0], err)
		}
		return fmt.Errorf("%s interrupted: %w", operation, err)
	}
	if len(notStarted) > 0 {
		// Unreachable for a DAG built by tgraph.Build (cycles are rejected
		// there), but fail loudly rather than report success.
		return fmt.Errorf("%s: %d step(s) never became ready (dependency cycle?): %v", operation, len(notStarted), notStarted)
	}
	return nil
}
