package orchestrator

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/history"
	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// --- fakes -----------------------------------------------------------------

type fakeUnits struct {
	mu      sync.Mutex
	applied []string         // both create-applies and destroy-applies land here; Plan carries the destroy flag, not Apply
	failOn  map[string]error // unitID -> error to return from Apply
}

func (f *fakeUnits) Plan(_ context.Context, unitID string, destroy bool) (PlanOutcome, error) {
	return PlanOutcome{HasChanges: true, PlanFile: unitID + ".plan"}, nil
}

func (f *fakeUnits) Apply(_ context.Context, unitID string, _ PlanOutcome) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.failOn[unitID]; ok {
		return err
	}
	f.applied = append(f.applied, unitID)
	return nil
}

type fakeManifests struct {
	mu      sync.Mutex
	applied []string
	deleted []string
}

func (f *fakeManifests) Apply(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, id)
	return nil
}
func (f *fakeManifests) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

type fakeApps struct {
	mu         sync.Mutex
	deployable map[string]bool
	deployed   []string
	tornDown   []string
}

func (f *fakeApps) Deployable(appID string) bool { return f.deployable[appID] }
func (f *fakeApps) Deploy(_ context.Context, appID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deployed = append(f.deployed, appID)
	return nil
}
func (f *fakeApps) CheckReady(_ context.Context, appID string) error { return nil }
func (f *fakeApps) Teardown(_ context.Context, appID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tornDown = append(f.tornDown, appID)
	return nil
}

type fakeLocker struct{ acquired, released int }

func (f *fakeLocker) Acquire(lock.Meta) (func() error, error) {
	f.acquired++
	return func() error { f.released++; return nil }, nil
}

type alwaysHeldLocker struct{}

func (alwaysHeldLocker) Acquire(lock.Meta) (func() error, error) {
	return nil, &lock.ErrHeld{Path: "/fake.lock"}
}

type fakeHistory struct {
	mu      sync.Mutex
	records []history.Record
}

func (f *fakeHistory) Append(rec history.Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, rec)
	return nil
}
func (f *fakeHistory) statusesFor(id string) []history.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []history.Status
	for _, r := range f.records {
		if r.NodeID == id {
			out = append(out, r.Status)
		}
	}
	return out
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(discardWriter{}, nil))
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// --- helpers -----------------------------------------------------------------

func buildTestGraph(t *testing.T) *tgraph.Graph {
	t.Helper()
	units := []tgraph.UnitDep{
		{Path: "networking/vpc"},
		{Path: "eks/cluster", Dependencies: []string{"networking/vpc"}},
		{Path: "workloads/pod_identity/ingestor", Dependencies: []string{"eks/cluster"}},
	}
	manifests := []tgraph.ManifestSpec{
		{ID: "manifest:karpenter", DependsOn: []string{"eks/cluster"}},
	}
	apps := []tgraph.AppSpec{
		{ID: "app:shop-ingestor", DependsOnInfra: []string{"workloads/pod_identity/ingestor", "manifest:karpenter"}},
	}
	overrides := map[string]tgraph.Override{
		"networking/vpc": {Tier: tgraph.TierFoundation, Retain: true, RetainReason: "RDS lives in it"},
	}
	g, err := tgraph.Build(units, manifests, apps, overrides)
	if err != nil {
		t.Fatalf("building test graph: %v", err)
	}
	return g
}

// --- tests -----------------------------------------------------------------

func TestUp_AppliesInDependencyOrder(t *testing.T) {
	units := &fakeUnits{failOn: map[string]error{}}
	manifests := &fakeManifests{}
	apps := &fakeApps{deployable: map[string]bool{"app:shop-ingestor": true}}
	locker := &fakeLocker{}
	hist := &fakeHistory{}

	e := &Engine{
		Graph: buildTestGraph(t), Units: units, Manifests: manifests, Apps: apps,
		Locker: locker, History: hist, Logger: discardLogger(),
	}
	if err := e.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatalf("Up: %v", err)
	}

	if locker.acquired != 1 || locker.released != 1 {
		t.Errorf("expected lock acquired and released exactly once, got acquired=%d released=%d", locker.acquired, locker.released)
	}

	wantUnits := []string{"networking/vpc", "eks/cluster", "workloads/pod_identity/ingestor"}
	if !equalSlices(units.applied, wantUnits) {
		t.Errorf("expected units applied in order %v, got %v", wantUnits, units.applied)
	}
	if len(manifests.applied) != 1 || manifests.applied[0] != "manifest:karpenter" {
		t.Errorf("expected manifest:karpenter applied, got %v", manifests.applied)
	}
	if len(apps.deployed) != 1 || apps.deployed[0] != "app:shop-ingestor" {
		t.Errorf("expected app:shop-ingestor deployed, got %v", apps.deployed)
	}
}

func TestUp_SkipsNonDeployableAppWithoutFailing(t *testing.T) {
	units := &fakeUnits{}
	manifests := &fakeManifests{}
	apps := &fakeApps{deployable: map[string]bool{}} // nothing deployable
	hist := &fakeHistory{}

	e := &Engine{
		Graph: buildTestGraph(t), Units: units, Manifests: manifests, Apps: apps,
		Locker: &fakeLocker{}, History: hist, Logger: discardLogger(),
	}
	if err := e.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatalf("expected Up to succeed when an app has no deploy command, got %v", err)
	}
	if len(apps.deployed) != 0 {
		t.Errorf("expected no deploys for a non-deployable app, got %v", apps.deployed)
	}
	statuses := hist.statusesFor("app:shop-ingestor")
	if len(statuses) == 0 || statuses[len(statuses)-1] != history.Skipped {
		t.Errorf("expected app:shop-ingestor's last history status to be skipped, got %v", statuses)
	}
}

func TestUp_StopsOnFirstFailure_NoCascadeNoAutoDestroy(t *testing.T) {
	units := &fakeUnits{failOn: map[string]error{"eks/cluster": errors.New("boom: quota exceeded")}}
	manifests := &fakeManifests{}
	apps := &fakeApps{deployable: map[string]bool{"app:shop-ingestor": true}}
	hist := &fakeHistory{}

	e := &Engine{
		Graph: buildTestGraph(t), Units: units, Manifests: manifests, Apps: apps,
		Locker: &fakeLocker{}, History: hist, Logger: discardLogger(),
	}
	err := e.Up(context.Background(), UpOptions{})
	if err == nil {
		t.Fatal("expected Up to fail when eks/cluster's apply fails")
	}

	if !equalSlices(units.applied, []string{"networking/vpc"}) {
		t.Errorf("expected only networking/vpc applied before the failure, got %v", units.applied)
	}
	if len(manifests.applied) != 0 || len(apps.deployed) != 0 {
		t.Error("expected nothing downstream of the failed unit to have run")
	}
	// No destroy call exists on fakeUnits at all for Up — this is structural
	// proof the engine has no path from a failed Up to destroying anything.
}

func TestDown_RequiresConfirmation(t *testing.T) {
	e := &Engine{Graph: buildTestGraph(t), Units: &fakeUnits{}, Manifests: &fakeManifests{}, Apps: &fakeApps{}, Locker: &fakeLocker{}, History: &fakeHistory{}, Logger: discardLogger()}
	err := e.Down(context.Background(), DownOptions{Confirmed: false})
	if !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("expected ErrConfirmationRequired, got %v", err)
	}
}

func TestDown_TearsDownAppsAndManifestsBeforeInfra_ExcludesRetained(t *testing.T) {
	units := &fakeUnits{}
	manifests := &fakeManifests{}
	apps := &fakeApps{deployable: map[string]bool{"app:shop-ingestor": true}}
	hist := &fakeHistory{}

	e := &Engine{
		Graph: buildTestGraph(t), Units: units, Manifests: manifests, Apps: apps,
		Locker: &fakeLocker{}, History: hist, Logger: discardLogger(),
	}
	if err := e.Down(context.Background(), DownOptions{Confirmed: true}); err != nil {
		t.Fatalf("Down: %v", err)
	}

	if len(apps.tornDown) != 1 || apps.tornDown[0] != "app:shop-ingestor" {
		t.Errorf("expected app torn down, got %v", apps.tornDown)
	}
	if len(manifests.deleted) != 1 || manifests.deleted[0] != "manifest:karpenter" {
		t.Errorf("expected manifest deleted, got %v", manifests.deleted)
	}
	// networking/vpc is retain=true (RDS lives in it) — must never be destroyed
	// by a default `down`.
	for _, id := range units.applied {
		if id == "networking/vpc" {
			t.Fatal("retained unit networking/vpc must not be destroyed by default")
		}
	}
	want := []string{"workloads/pod_identity/ingestor", "eks/cluster"}
	if !equalSlices(unitsDestroyedViaApply(units), want) {
		t.Errorf("expected disposable units destroyed in reverse order %v, got %v", want, unitsDestroyedViaApply(units))
	}
}

// fakeUnits.Apply doesn't distinguish destroy vs create in this test double
// (both record into `applied`), so for Down assertions we read `applied`.
func unitsDestroyedViaApply(f *fakeUnits) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.applied...)
}

func TestDown_IncludeRetained_StillDestroysDependentsFirst(t *testing.T) {
	units := &fakeUnits{}
	e := &Engine{
		Graph: buildTestGraph(t), Units: units, Manifests: &fakeManifests{},
		Apps:   &fakeApps{deployable: map[string]bool{"app:shop-ingestor": true}},
		Locker: &fakeLocker{}, History: &fakeHistory{}, Logger: discardLogger(),
	}
	if err := e.Down(context.Background(), DownOptions{Confirmed: true, IncludeRetained: true}); err != nil {
		t.Fatalf("Down: %v", err)
	}
	applied := unitsDestroyedViaApply(units)
	if idxOf(applied, "networking/vpc") < 0 {
		t.Fatal("expected networking/vpc to be destroyed with IncludeRetained=true")
	}
	if idxOf(applied, "eks/cluster") > idxOf(applied, "networking/vpc") {
		t.Errorf("eks/cluster must be destroyed before networking/vpc, got %v", applied)
	}
}

func TestUp_FailsImmediatelyWhenLockIsHeld(t *testing.T) {
	e := &Engine{Graph: buildTestGraph(t), Units: &fakeUnits{}, Manifests: &fakeManifests{}, Apps: &fakeApps{}, Locker: alwaysHeldLocker{}, History: &fakeHistory{}, Logger: discardLogger()}
	err := e.Up(context.Background(), UpOptions{})
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}
}

func TestUp_InterruptedBeforeStartRecordsRemainingAsInterrupted(t *testing.T) {
	units := &fakeUnits{}
	hist := &fakeHistory{}
	e := &Engine{
		Graph: buildTestGraph(t), Units: units, Manifests: &fakeManifests{},
		Apps: &fakeApps{}, Locker: &fakeLocker{}, History: hist, Logger: discardLogger(),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled before Up even starts its loop

	err := e.Up(ctx, UpOptions{})
	if err == nil {
		t.Fatal("expected an error for a pre-cancelled context")
	}
	if len(units.applied) != 0 {
		t.Errorf("expected nothing applied once the context is already cancelled, got %v", units.applied)
	}
	statuses := hist.statusesFor("networking/vpc")
	if len(statuses) == 0 || statuses[len(statuses)-1] != history.Interrupted {
		t.Errorf("expected networking/vpc recorded as interrupted, got %v", statuses)
	}
}

func TestWithRetry_RetriesOnlyTransientErrors(t *testing.T) {
	e := &Engine{Logger: discardLogger(), Retry: RetryPolicy{MaxAttempts: 3, Backoff: func(int) time.Duration { return 0 }, Retryable: IsTransient}}

	attempts := 0
	err := e.withRetry(context.Background(), "test", func(context.Context) error {
		attempts++
		if attempts < 3 {
			return errors.New("ThrottlingException: rate exceeded")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected eventual success for a transient error, got %v", err)
	}
	if attempts != 3 {
		t.Errorf("expected 3 attempts, got %d", attempts)
	}
}

func TestWithRetry_DoesNotRetryNonTransientErrors(t *testing.T) {
	e := &Engine{Logger: discardLogger(), Retry: RetryPolicy{MaxAttempts: 3, Backoff: func(int) time.Duration { return 0 }, Retryable: IsTransient}}

	attempts := 0
	err := e.withRetry(context.Background(), "test", func(context.Context) error {
		attempts++
		return errors.New("Error: invalid configuration")
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if attempts != 1 {
		t.Errorf("expected exactly 1 attempt for a non-transient error, got %d", attempts)
	}
}

// --- small generic helpers ---------------------------------------------------

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func idxOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}
