package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// barrierUnits records start/finish events and can make named units block
// until every unit in a "rendezvous" group has started - proving they were
// in flight at the same time.
type barrierUnits struct {
	mu       sync.Mutex
	events   []string // "start:X" / "end:X"
	failOn   map[string]error
	group    map[string]bool
	arrived  int
	released chan struct{}
}

func newBarrierUnits(group ...string) *barrierUnits {
	g := map[string]bool{}
	for _, id := range group {
		g[id] = true
	}
	return &barrierUnits{group: g, released: make(chan struct{}), failOn: map[string]error{}}
}

func (b *barrierUnits) Plan(_ context.Context, id string, _ bool) (PlanOutcome, error) {
	return PlanOutcome{HasChanges: true}, nil
}

func (b *barrierUnits) Apply(_ context.Context, id string, _ PlanOutcome) error {
	b.mu.Lock()
	b.events = append(b.events, "start:"+id)
	inGroup := b.group[id]
	if inGroup {
		b.arrived++
		if b.arrived == len(b.group) {
			close(b.released)
		}
	}
	b.mu.Unlock()

	if inGroup {
		select {
		case <-b.released:
		case <-time.After(2 * time.Second):
			return errors.New("rendezvous timed out: group members were not in flight concurrently")
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, "end:"+id)
	return b.failOn[id]
}

func (b *barrierUnits) index(event string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, e := range b.events {
		if e == event {
			return i
		}
	}
	return -1
}

// a, b independent; c depends on both.
func diamondGraph(t *testing.T) *tgraph.Graph {
	t.Helper()
	g, err := tgraph.Build([]tgraph.UnitDep{
		{Path: "a"},
		{Path: "b"},
		{Path: "c", Dependencies: []string{"a", "b"}},
	}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return g
}

func newTestEngine(g *tgraph.Graph, u UnitExecutor, parallelism int) *Engine {
	return &Engine{
		Graph: g, Units: u, Manifests: &fakeManifests{}, Apps: &fakeApps{},
		Locker: &fakeLocker{}, History: &fakeHistory{}, Logger: discardLogger(),
		Parallelism: parallelism,
	}
}

func TestUp_Parallel_IndependentStepsRunConcurrently_DependentsWait(t *testing.T) {
	u := newBarrierUnits("a", "b")
	e := newTestEngine(diamondGraph(t), u, 4)

	if err := e.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	cStart := u.index("start:c")
	if cStart < 0 || cStart < u.index("end:a") || cStart < u.index("end:b") {
		t.Errorf("c must start only after a and b finished; events=%v", u.events)
	}
}

func TestDown_Parallel_IsReverseGraph(t *testing.T) {
	// Down: c first (it depends on a and b), then a and b concurrently.
	u := newBarrierUnits("a", "b")
	e := newTestEngine(diamondGraph(t), u, 4)

	if err := e.Down(context.Background(), DownOptions{Confirmed: true}); err != nil {
		t.Fatalf("Down: %v", err)
	}
	cEnd := u.index("end:c")
	if cEnd < 0 || u.index("start:a") < cEnd || u.index("start:b") < cEnd {
		t.Errorf("a and b must be torn down only after c; events=%v", u.events)
	}
}

func TestUp_Parallelism1_IsSequentialInUpOrder(t *testing.T) {
	u := newBarrierUnits() // no rendezvous group
	g := diamondGraph(t)
	e := newTestEngine(g, u, 1)

	if err := e.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	var want []string
	for _, id := range g.UpOrder() {
		want = append(want, "start:"+id, "end:"+id)
	}
	if !equalSlices(u.events, want) {
		t.Errorf("parallelism=1 should be strictly sequential in UpOrder\n got %v\nwant %v", u.events, want)
	}
}

func TestUp_Parallel_FailureStopsNewStepsButLetsInFlightFinish(t *testing.T) {
	u := newBarrierUnits("a", "b")
	u.failOn["a"] = errors.New("boom")
	e := newTestEngine(diamondGraph(t), u, 4)

	err := e.Up(context.Background(), UpOptions{})
	if err == nil {
		t.Fatal("expected failure")
	}
	if u.index("end:b") < 0 {
		t.Errorf("b was in flight alongside a and should have been allowed to finish; events=%v", u.events)
	}
	if u.index("start:c") >= 0 {
		t.Errorf("c depends on the failed a and must never start; events=%v", u.events)
	}
}

type fakeOutputErr struct{ out string }

func (f fakeOutputErr) Error() string {
	return "terragrunt plan: exit code 1: WARN unrelated first line"
}
func (f fakeOutputErr) CombinedOutput() string { return f.out }

func TestIsTransient_LooksAtFullCommandOutput(t *testing.T) {
	sso := fakeOutputErr{out: "Error: No valid credential sources found\nError: failed to refresh cached credentials, operation error SSO: GetRoleCredentials, https response error StatusCode: 0, RequestID: ,"}
	if !IsTransient(sso) {
		t.Error("SSO credential refresh network failure should be transient")
	}
	real := fakeOutputErr{out: "Error: Unsupported argument"}
	if IsTransient(real) {
		t.Error("a real configuration error must not be retried")
	}
}

// flakyUnits fails the first Apply of a unit with a transient error, then
// succeeds; it records how many times each unit was PLANNED.
type flakyUnits struct {
	mu      sync.Mutex
	planned map[string]int
	applied map[string]int
}

func (f *flakyUnits) Plan(_ context.Context, id string, _ bool) (PlanOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planned[id]++
	return PlanOutcome{HasChanges: true, PlanFile: id + ".plan"}, nil
}

func (f *flakyUnits) Apply(_ context.Context, id string, _ PlanOutcome) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied[id]++
	if f.applied[id] == 1 {
		return fakeOutputErr{out: "Error: deleting EC2 EIP: api error InvalidNetworkInterfaceID.NotFound"}
	}
	return nil
}

func TestRetry_ReplansBeforeReapplying(t *testing.T) {
	g, err := tgraph.Build([]tgraph.UnitDep{{Path: "networking/nat"}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := &flakyUnits{planned: map[string]int{}, applied: map[string]int{}}
	e := newTestEngine(g, u, 1)
	e.Retry = RetryPolicy{MaxAttempts: 3, Backoff: func(int) time.Duration { return 0 }, Retryable: IsTransient}

	if err := e.Down(context.Background(), DownOptions{Confirmed: true}); err != nil {
		t.Fatalf("Down should succeed after a transient failure: %v", err)
	}
	if u.applied["networking/nat"] != 2 || u.planned["networking/nat"] != 2 {
		t.Errorf("expected plan+apply twice (re-plan on retry), got planned=%d applied=%d", u.planned["networking/nat"], u.applied["networking/nat"])
	}
}
