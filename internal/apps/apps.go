// Package apps turns application manifest entries (from lifecycle.yaml) into
// executable deploy/readiness/teardown steps. An application with no deploy
// command configured (Status "not_ready") is a first-class, expected state —
// the orchestrator skips it with a warning rather than failing `up` — not an
// error condition, because this program's first target environment
// (commerce-intel's shop_ingestor/shop_analytics/shop_notifier) genuinely has
// no Helm chart/manifests yet.
package apps

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

const defaultTimeout = 2 * time.Minute

type App struct {
	Name           string
	RepoPath       string
	Namespace      string
	Status         string
	DependsOnInfra []string
	DependsOnApps  []string
	Deploy         []string
	Readiness      []string
	Teardown       []string
	Timeout        time.Duration
	Retries        int
	Retention      string
}

// ID is this app's node ID in the shared execution graph.
func (a App) ID() string { return "app:" + a.Name }

// Deployable reports whether this app has an actual deploy command — false
// for Status "not_ready" entries, which exist in the manifest (real repo
// path, real infra dependencies) purely so the mechanism is in place once a
// deploy command exists.
func (a App) Deployable() bool { return len(a.Deploy) > 0 }

// FromConfig converts the raw manifest entries into Apps, applying defaults.
func FromConfig(entries []config.AppEntry) []App {
	out := make([]App, 0, len(entries))
	for _, e := range entries {
		timeout := defaultTimeout
		if e.TimeoutSeconds > 0 {
			timeout = time.Duration(e.TimeoutSeconds) * time.Second
		}
		out = append(out, App{
			Name:           e.Name,
			RepoPath:       e.RepoPath,
			Namespace:      e.Namespace,
			Status:         e.Status,
			DependsOnInfra: e.DependsOnInfra,
			DependsOnApps:  e.DependsOnApps,
			Deploy:         e.Deploy,
			Readiness:      e.Readiness,
			Teardown:       e.Teardown,
			Timeout:        timeout,
			Retries:        e.Retries,
			Retention:      e.Retention,
		})
	}
	return out
}

// GraphSpecs builds the tgraph.AppSpec list for Build, translating
// app-name dependencies into graph node IDs.
func GraphSpecs(apps []App) []tgraph.AppSpec {
	out := make([]tgraph.AppSpec, 0, len(apps))
	for _, a := range apps {
		depApps := make([]string, 0, len(a.DependsOnApps))
		for _, dep := range a.DependsOnApps {
			depApps = append(depApps, "app:"+dep)
		}
		out = append(out, tgraph.AppSpec{
			ID:             a.ID(),
			DependsOnInfra: a.DependsOnInfra,
			DependsOnApps:  depApps,
		})
	}
	return out
}

var ErrNotDeployable = errors.New("app has no deploy command configured")

func runStep(ctx context.Context, r runx.Runner, dir string, argv []string, timeout time.Duration) error {
	if len(argv) == 0 {
		return ErrNotDeployable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := r.Run(ctx, runx.Cmd{Dir: dir, Name: argv[0], Args: argv[1:], Stream: true})
	return err
}

// Deploy runs the app's configured deploy command.
func Deploy(ctx context.Context, r runx.Runner, a App) error {
	if !a.Deployable() {
		return ErrNotDeployable
	}
	if err := runStep(ctx, r, a.RepoPath, a.Deploy, a.Timeout); err != nil {
		return fmt.Errorf("deploying %s: %w", a.Name, err)
	}
	return nil
}

// CheckReady runs the app's configured readiness command (expected to block,
// bounded by the app's own timeout, until actually ready — e.g. `kubectl
// rollout status`).
func CheckReady(ctx context.Context, r runx.Runner, a App) error {
	if len(a.Readiness) == 0 {
		return nil
	}
	if err := runStep(ctx, r, a.RepoPath, a.Readiness, a.Timeout); err != nil {
		return fmt.Errorf("waiting for %s to become ready: %w", a.Name, err)
	}
	return nil
}

// Teardown runs the app's configured teardown command.
func Teardown(ctx context.Context, r runx.Runner, a App) error {
	if len(a.Teardown) == 0 {
		return nil
	}
	if err := runStep(ctx, r, a.RepoPath, a.Teardown, a.Timeout); err != nil {
		return fmt.Errorf("tearing down %s: %w", a.Name, err)
	}
	return nil
}
