package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/history"
	"github.com/hegarty/eks-lifecycle/internal/orchestrator"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// fakeUnits is a UnitExecutor whose Plan result per unit ID is fixed by the
// test, so determineResumePoint can be exercised without any real
// Terragrunt/AWS calls.
type fakeUnits struct {
	hasChanges map[string]bool // unitID -> outcome.HasChanges
	planCalls  []string
}

func (f *fakeUnits) Plan(ctx context.Context, unitID string, destroy bool) (orchestrator.PlanOutcome, error) {
	f.planCalls = append(f.planCalls, unitID)
	return orchestrator.PlanOutcome{HasChanges: f.hasChanges[unitID]}, nil
}

func (f *fakeUnits) Apply(ctx context.Context, unitID string, outcome orchestrator.PlanOutcome) error {
	return nil
}

func buildTestGraph(t *testing.T, ids ...string) *tgraph.Graph {
	t.Helper()
	units := make([]tgraph.UnitDep, len(ids))
	for i, id := range ids {
		var deps []string
		if i > 0 {
			deps = []string{ids[i-1]}
		}
		units[i] = tgraph.UnitDep{Path: id, Dependencies: deps}
	}
	g, err := tgraph.Build(units, nil, nil, nil)
	if err != nil {
		t.Fatalf("building test graph: %v", err)
	}
	return g
}

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{Lock: config.LockSpec{Dir: filepath.Join(t.TempDir(), "lock")}}
}

// TestDetermineResumePoint_PartiallyFailedUnitIsNotSkipped is the regression
// test for the bug found 2026-11-22: a unit whose apply previously failed
// partway through (some resources created, some not) still has a state
// object in S3 the moment any apply first touches it - so resume must never
// treat "a state object exists" as "this unit is done". It must actually
// replan the unit and trust HasChanges, exactly like a normal up/down would.
func TestDetermineResumePoint_PartiallyFailedUnitIsNotSkipped(t *testing.T) {
	g := buildTestGraph(t, "a", "b", "c")
	cfg := testConfig(t)

	// Record history as if "b" already succeeded - this is exactly the
	// misleading signal the real bug trusted. A real replan of "b" below
	// still reports HasChanges: true (its association resource never got
	// created), so resume must stop at "b", not skip past it to "c".
	if err := history.Append(historyPath(cfg), history.Record{Operation: "up", NodeID: "a", Status: history.Succeeded}); err != nil {
		t.Fatal(err)
	}
	if err := history.Append(historyPath(cfg), history.Record{Operation: "up", NodeID: "b", Status: history.Succeeded}); err != nil {
		t.Fatal(err)
	}

	units := &fakeUnits{hasChanges: map[string]bool{
		"a": false, // genuinely converged
		"b": true,  // partially applied - still has real pending changes
		"c": true,
	}}

	from, err := determineResumePoint(context.Background(), units, cfg, g, "up")
	if err != nil {
		t.Fatalf("determineResumePoint: %v", err)
	}
	if from != "b" {
		t.Fatalf("resume point = %q, want %q (history falsely claims b succeeded; its plan says otherwise)", from, "b")
	}
}

func TestDetermineResumePoint_NothingLeftToDo(t *testing.T) {
	g := buildTestGraph(t, "a", "b")
	cfg := testConfig(t)
	units := &fakeUnits{hasChanges: map[string]bool{"a": false, "b": false}}

	from, err := determineResumePoint(context.Background(), units, cfg, g, "up")
	if err != nil {
		t.Fatalf("determineResumePoint: %v", err)
	}
	if from != "" {
		t.Fatalf("resume point = %q, want empty (nothing left to do)", from)
	}
}

func TestDetermineResumePoint_StopsAtFirstRealChange(t *testing.T) {
	g := buildTestGraph(t, "a", "b", "c")
	cfg := testConfig(t)
	units := &fakeUnits{hasChanges: map[string]bool{"a": false, "b": false, "c": true}}

	from, err := determineResumePoint(context.Background(), units, cfg, g, "up")
	if err != nil {
		t.Fatalf("determineResumePoint: %v", err)
	}
	if from != "c" {
		t.Fatalf("resume point = %q, want %q", from, "c")
	}
	if len(units.planCalls) != 3 {
		t.Fatalf("expected a and b to also be replanned (not skipped on a cheaper signal), got calls: %v", units.planCalls)
	}
}
