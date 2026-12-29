package tgraph

import (
	"reflect"
	"testing"
)

func idx(order []string, id string) int {
	for i, v := range order {
		if v == id {
			return i
		}
	}
	return -1
}

func TestBuild_UpOrderRespectsDependencies(t *testing.T) {
	units := []UnitDep{
		{Path: "networking/vpc"},
		{Path: "networking/nat", Dependencies: []string{"networking/vpc"}},
		{Path: "eks/cluster", Dependencies: []string{"networking/vpc"}},
		{Path: "eks/system_node_group", Dependencies: []string{"eks/cluster"}},
		{Path: "eks/addons/cilium", Dependencies: []string{"eks/cluster"}},
	}
	overrides := map[string]Override{
		// finding 6: addons need the node group, but Terragrunt's own graph
		// has no `dependency` block for it.
		"eks/addons/cilium": {ExtraDependsOn: []string{"eks/system_node_group"}},
	}

	g, err := Build(units, nil, nil, overrides)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	order := g.UpOrder()

	if idx(order, "networking/vpc") >= idx(order, "networking/nat") {
		t.Errorf("vpc must precede nat, got order %v", order)
	}
	if idx(order, "eks/cluster") >= idx(order, "eks/system_node_group") {
		t.Errorf("cluster must precede system_node_group, got order %v", order)
	}
	if idx(order, "eks/system_node_group") >= idx(order, "eks/addons/cilium") {
		t.Errorf("system_node_group must precede addons/cilium (hidden edge), got order %v", order)
	}
}

func TestBuild_DetectsCycle(t *testing.T) {
	units := []UnitDep{
		{Path: "a", Dependencies: []string{"b"}},
		{Path: "b", Dependencies: []string{"a"}},
	}
	_, err := Build(units, nil, nil, nil)
	if err == nil {
		t.Fatal("expected a cycle error, got nil")
	}
	var cycleErr *CycleError
	if !asCycleError(err, &cycleErr) {
		t.Fatalf("expected *CycleError, got %T: %v", err, err)
	}
	if len(cycleErr.Remaining) != 2 {
		t.Fatalf("expected both nodes reported as remaining, got %v", cycleErr.Remaining)
	}
}

func asCycleError(err error, target **CycleError) bool {
	ce, ok := err.(*CycleError)
	if ok {
		*target = ce
	}
	return ok
}

func TestBuild_UnknownDependencyEdgeFailsLoud(t *testing.T) {
	units := []UnitDep{{Path: "a", Dependencies: []string{"does-not-exist"}}}
	if _, err := Build(units, nil, nil, nil); err == nil {
		t.Fatal("expected an error for an edge pointing at an unknown node")
	}
}

func TestDownOrder_IsReverseOfUp(t *testing.T) {
	units := []UnitDep{
		{Path: "a"},
		{Path: "b", Dependencies: []string{"a"}},
		{Path: "c", Dependencies: []string{"b"}},
	}
	g, err := Build(units, nil, nil, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	up := g.UpOrder()
	down := g.DownOrder(false)

	want := make([]string, len(up))
	for i, id := range up {
		want[len(up)-1-i] = id
	}
	if !reflect.DeepEqual(down, want) {
		t.Fatalf("down order %v is not the reverse of up order %v", down, up)
	}
}

func TestDownOrder_ExcludesRetainedUnlessIncluded(t *testing.T) {
	units := []UnitDep{
		{Path: "networking/vpc"},
		{Path: "workloads/rds", Dependencies: []string{"networking/vpc"}},
		{Path: "eks/cluster", Dependencies: []string{"networking/vpc"}},
	}
	overrides := map[string]Override{
		"networking/vpc": {Tier: TierFoundation, Retain: true, RetainReason: "RDS lives in it"},
		"workloads/rds":  {Tier: TierFoundation, Retain: true, RetainReason: "deletion_protection=true"},
	}
	g, err := Build(units, nil, nil, overrides)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	down := g.DownOrder(false)
	for _, id := range down {
		if id == "networking/vpc" || id == "workloads/rds" {
			t.Errorf("retained unit %q must not appear in DownOrder(false), got %v", id, down)
		}
	}
	if idx(down, "eks/cluster") < 0 {
		t.Errorf("disposable unit eks/cluster must appear in DownOrder(false), got %v", down)
	}

	downAll := g.DownOrder(true)
	if idx(downAll, "networking/vpc") < 0 || idx(downAll, "workloads/rds") < 0 {
		t.Errorf("DownOrder(true) must include retained units, got %v", downAll)
	}
	// Even when included, a dependent must still be destroyed before its
	// dependency: workloads/rds before networking/vpc.
	if idx(downAll, "workloads/rds") > idx(downAll, "networking/vpc") {
		t.Errorf("workloads/rds must be destroyed before networking/vpc, got %v", downAll)
	}
}

func TestBuild_AppsOrderedWithInfraAndEachOther(t *testing.T) {
	units := []UnitDep{
		{Path: "eks/cluster"},
		{Path: "workloads/pod_identity/ingestor", Dependencies: []string{"eks/cluster"}},
	}
	apps := []AppSpec{
		{ID: "app:shop-ingestor", DependsOnInfra: []string{"workloads/pod_identity/ingestor"}},
		{ID: "app:shop-analytics", DependsOnApps: []string{"app:shop-ingestor"}},
	}
	g, err := Build(units, nil, apps, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	order := g.UpOrder()
	if idx(order, "workloads/pod_identity/ingestor") >= idx(order, "app:shop-ingestor") {
		t.Errorf("infra must precede the app depending on it, got %v", order)
	}
	if idx(order, "app:shop-ingestor") >= idx(order, "app:shop-analytics") {
		t.Errorf("shop-ingestor must precede shop-analytics, got %v", order)
	}
}

// TestDownOrder_ProtectedNeverDestroyed: a protected unit (every Secrets
// Manager unit) is left out of the down order even with --include-retained,
// and is retained foundation whatever its override said, while its
// dependents are still torn down.
func TestDownOrder_ProtectedNeverDestroyed(t *testing.T) {
	units := []UnitDep{
		{Path: "workloads/secrets/app"},
		{Path: "workloads/pod_identity/app", Dependencies: []string{"workloads/secrets/app"}},
	}
	overrides := map[string]Override{
		"workloads/secrets/app": {Protected: true, ProtectedReason: "secret"},
	}
	g, err := Build(units, nil, nil, overrides)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, include := range []bool{false, true} {
		down := g.DownOrder(include)
		if idx(down, "workloads/secrets/app") >= 0 {
			t.Errorf("DownOrder(%v) must never include a protected unit, got %v", include, down)
		}
		if idx(down, "workloads/pod_identity/app") < 0 {
			t.Errorf("DownOrder(%v) must still tear down the secret's dependents, got %v", include, down)
		}
	}
	for _, n := range g.Nodes() {
		if n.ID == "workloads/secrets/app" && (!n.Retain || n.Tier != TierFoundation || n.RetainReason != "secret") {
			t.Errorf("protected unit should be a retained foundation with its reason, got %+v", n)
		}
	}
}
