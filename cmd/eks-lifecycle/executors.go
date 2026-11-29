package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hegarty/eks-lifecycle/internal/apps"
	"github.com/hegarty/eks-lifecycle/internal/awscli"
	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/orchestrator"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/terragrunt"
)

// terragruntUnitExecutor adapts internal/terragrunt to orchestrator.UnitExecutor.
//
// When preplanned is non-nil, Plan looks up an already-reviewed outcome
// instead of running `terragrunt plan` again — this is what makes
// `up --plan DIR`/`down --plan DIR` apply exactly the plan a human reviewed
// earlier, rather than a fresh, unreviewed recomputation. When preplanned is
// nil, Plan always runs fresh (the no-`--plan`-flag path: plan immediately
// followed by apply of that same plan, within one invocation).
type terragruntUnitExecutor struct {
	repoPath   string
	planDir    string
	runner     runx.Runner
	preplanned map[string]plannedUnit

	// For the destroy-plan short-circuit (see Plan). Empty stateBucket
	// disables it.
	profile     string
	stateBucket string
}

func (t *terragruntUnitExecutor) Plan(ctx context.Context, unitID string, destroy bool) (orchestrator.PlanOutcome, error) {
	if t.preplanned != nil {
		pu, ok := t.preplanned[unitID]
		if !ok {
			return orchestrator.PlanOutcome{}, fmt.Errorf("no saved plan found for %s in %s — the plan is stale; re-run `eks-lifecycle plan`", unitID, t.planDir)
		}
		if _, err := os.Stat(pu.PlanFile); err != nil {
			return orchestrator.PlanOutcome{}, fmt.Errorf("saved plan file for %s is missing (%s): %w — re-run `eks-lifecycle plan`", unitID, pu.PlanFile, err)
		}
		return orchestrator.PlanOutcome{HasChanges: pu.HasChanges, PlanFile: pu.PlanFile}, nil
	}

	// A unit whose state holds no managed resources is already gone: skip
	// Terragrunt, which can't even parse it once its dependencies are
	// destroyed. This is what makes `down` re-runnable after a partial
	// teardown.
	if destroy && t.stateBucket != "" {
		n, err := awscli.ManagedResourceCount(ctx, t.runner, t.profile, t.stateBucket, config.StateKey(unitID))
		if err == nil && n == 0 {
			return orchestrator.PlanOutcome{HasChanges: false}, nil
		}
	}

	dir := filepath.Join(t.repoPath, unitID)
	out := filepath.Join(t.planDir, unitSlug(unitID)+".tfplan")
	res, err := terragrunt.Plan(ctx, t.runner, dir, out, destroy)
	if err != nil {
		return orchestrator.PlanOutcome{}, err
	}
	return orchestrator.PlanOutcome{HasChanges: res.HasChanges, PlanFile: res.PlanFile}, nil
}

func (t *terragruntUnitExecutor) Apply(ctx context.Context, unitID string, outcome orchestrator.PlanOutcome) error {
	dir := filepath.Join(t.repoPath, unitID)
	return terragrunt.Apply(ctx, t.runner, dir, outcome.PlanFile)
}

// manifestStepExecutor adapts the kubectl-applied manifest entries to
// orchestrator.ManifestExecutor.
type manifestStepExecutor struct {
	repoPath string
	runner   runx.Runner
	byID     map[string]config.ManifestEntry
}

func newManifestStepExecutor(repoPath string, runner runx.Runner, entries []config.ManifestEntry) *manifestStepExecutor {
	byID := make(map[string]config.ManifestEntry, len(entries))
	for _, e := range entries {
		byID[manifestNodeID(e.Name)] = e
	}
	return &manifestStepExecutor{repoPath: repoPath, runner: runner, byID: byID}
}

func (m *manifestStepExecutor) Apply(ctx context.Context, id string) error {
	entry, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("no manifest entry configured for %s", id)
	}
	return runArgv(ctx, m.runner, m.repoPath, entry.ApplyArgs)
}

func (m *manifestStepExecutor) Delete(ctx context.Context, id string) error {
	entry, ok := m.byID[id]
	if !ok {
		return fmt.Errorf("no manifest entry configured for %s", id)
	}
	err := runArgv(ctx, m.runner, m.repoPath, entry.DeleteArgs)
	if err != nil && resourceTypeGone(err) {
		// The CRDs for these objects are already uninstalled (e.g. resuming a
		// teardown that got past addons/karpenter_crds), so no objects of
		// that kind can exist. `kubectl delete --ignore-not-found` covers
		// missing objects, not missing types. Any post-delete wait (e.g.
		// Karpenter instances terminated) still runs and still verifies.
		return nil
	}
	return err
}

// resourceTypeGone reports whether a kubectl delete failed only because the
// resource kind no longer exists in the API (its CRD is gone).
func resourceTypeGone(err error) bool {
	var exitErr *runx.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	out := exitErr.Result.Stdout + exitErr.Result.Stderr
	if !strings.Contains(out, "resource mapping not found") && !strings.Contains(out, "no matches for kind") {
		return false
	}
	// Only if EVERY error line is of that kind - a real failure mixed in
	// must still fail the step.
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "error:") &&
			!strings.Contains(line, "resource mapping not found") && !strings.Contains(line, "no matches for kind") {
			return false
		}
	}
	return true
}

func runArgv(ctx context.Context, r runx.Runner, dir string, argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("empty command")
	}
	_, err := r.Run(ctx, runx.Cmd{Dir: dir, Name: argv[0], Args: argv[1:], Stream: true})
	return err
}

// appStepExecutor adapts internal/apps to orchestrator.AppExecutor.
type appStepExecutor struct {
	runner runx.Runner
	byID   map[string]apps.App
}

func newAppStepExecutor(runner runx.Runner, appList []apps.App) *appStepExecutor {
	byID := make(map[string]apps.App, len(appList))
	for _, a := range appList {
		byID[a.ID()] = a
	}
	return &appStepExecutor{runner: runner, byID: byID}
}

func (a *appStepExecutor) Deployable(id string) bool { return a.byID[id].Deployable() }
func (a *appStepExecutor) Deploy(ctx context.Context, id string) error {
	return apps.Deploy(ctx, a.runner, a.byID[id])
}
func (a *appStepExecutor) CheckReady(ctx context.Context, id string) error {
	return apps.CheckReady(ctx, a.runner, a.byID[id])
}
func (a *appStepExecutor) Teardown(ctx context.Context, id string) error {
	return apps.Teardown(ctx, a.runner, a.byID[id])
}
