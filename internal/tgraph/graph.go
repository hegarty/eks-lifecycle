// Package tgraph builds and orders the execution graph for one environment:
// Terragrunt units (from Terragrunt's own dependency discovery), kubectl-applied
// manifest steps, and application deploys, merged with the hand-declared extra
// edges and tier/retention metadata that Terragrunt itself can't express.
//
// This package does no I/O of its own — callers feed it already-discovered
// data — so it has no laptop-specific paths and no AWS/exec dependency,
// making it the part of this program most directly reusable by a future
// non-laptop runner.
package tgraph

import (
	"fmt"
	"sort"
)

type Kind string

const (
	KindUnit     Kind = "unit"     // a Terragrunt unit directory
	KindManifest Kind = "manifest" // a kubectl-applied step outside Terragrunt
	KindApp      Kind = "application"
)

type Tier string

const (
	TierFoundation Tier = "foundation" // durable; retained by default across a down
	TierDisposable Tier = "disposable" // recreated on every up
)

// Node is one vertex in the graph: a Terragrunt unit, a manifest step, or an
// application. DependsOn holds resolved node IDs (same ID space across kinds,
// so an application can depend on a Terragrunt unit and vice versa isn't
// needed but is not forbidden).
type Node struct {
	ID           string
	Kind         Kind
	Tier         Tier
	Retain       bool
	RetainReason string
	// Protected nodes are never torn down, not even with --include-retained
	// (e.g. every Secrets Manager unit: their values are populated out of
	// band and can't be recreated by Terraform).
	Protected bool
	DependsOn []string
}

type Graph struct {
	nodes map[string]*Node
	order []string // topological, "up" order; computed once at Build time
}

// UnitDep is the shape terragrunt.Discover produces: one Terragrunt unit and
// the dependency paths Terragrunt itself resolved via `dependency` blocks.
type UnitDep struct {
	Path         string
	Dependencies []string
}

// Override carries the metadata Terragrunt's own graph can't express: tier,
// retention, and extra dependency edges for hidden ordering requirements
// (e.g. a Helm addon that needs a schedulable node but has no `dependency`
// block on the node group).
type Override struct {
	Tier           Tier
	Retain         bool
	RetainReason   string
	ExtraDependsOn []string
	// Protected implies Retain and Tier foundation, and excludes the unit
	// from every DownOrder, including DownOrder(true).
	Protected       bool
	ProtectedReason string
}

// ManifestSpec is a non-Terragrunt, kubectl-applied step (e.g. Karpenter's
// NodePool/EC2NodeClass manifests).
type ManifestSpec struct {
	ID        string
	DependsOn []string
	Retain    bool
}

// AppSpec is the subset of an application manifest entry the graph cares
// about for ordering; deploy/readiness/teardown commands live in internal/apps.
type AppSpec struct {
	ID             string // "app:<name>"
	DependsOnInfra []string
	DependsOnApps  []string
}

// CycleError reports the node IDs that could not be ordered because they (or
// something they transitively depend on) sit in a dependency cycle.
type CycleError struct {
	Remaining []string
}

func (e *CycleError) Error() string {
	return fmt.Sprintf("dependency cycle detected among: %v", e.Remaining)
}

// Build assembles the full graph from Terragrunt's own discovery plus the
// hand-declared overrides/manifests/apps, then computes a deterministic
// topological order. It returns a *CycleError (wrapped) if the merged graph
// isn't a DAG — this should never happen from Terragrunt's own output alone,
// but a careless override (e.g. an app depending on itself transitively)
// could introduce one, so it's checked unconditionally.
func Build(units []UnitDep, manifests []ManifestSpec, apps []AppSpec, overrides map[string]Override) (*Graph, error) {
	g := &Graph{nodes: make(map[string]*Node)}

	for _, u := range units {
		n := &Node{ID: u.Path, Kind: KindUnit, Tier: TierDisposable, DependsOn: append([]string(nil), u.Dependencies...)}
		if ov, ok := overrides[u.Path]; ok {
			if ov.Tier != "" {
				n.Tier = ov.Tier
			}
			n.Retain = ov.Retain
			n.RetainReason = ov.RetainReason
			n.DependsOn = append(n.DependsOn, ov.ExtraDependsOn...)
			if ov.Protected {
				n.Protected, n.Retain, n.Tier = true, true, TierFoundation
				if n.RetainReason == "" {
					n.RetainReason = ov.ProtectedReason
				}
			}
		}
		g.nodes[n.ID] = n
	}

	for _, m := range manifests {
		g.nodes[m.ID] = &Node{
			ID:        m.ID,
			Kind:      KindManifest,
			Tier:      TierDisposable,
			Retain:    m.Retain,
			DependsOn: append([]string(nil), m.DependsOn...),
		}
	}

	for _, a := range apps {
		deps := append([]string(nil), a.DependsOnInfra...)
		deps = append(deps, a.DependsOnApps...)
		g.nodes[a.ID] = &Node{
			ID:        a.ID,
			Kind:      KindApp,
			Tier:      TierDisposable,
			DependsOn: deps,
		}
	}

	// Validate every edge points at a known node before sorting, so a typo'd
	// override or app dependency fails loudly with the offending edge named,
	// rather than silently being dropped by the sort.
	for _, n := range g.nodes {
		for _, dep := range n.DependsOn {
			if _, ok := g.nodes[dep]; !ok {
				return nil, fmt.Errorf("node %q depends on unknown node %q", n.ID, dep)
			}
		}
	}

	order, err := topoSort(g.nodes)
	if err != nil {
		return nil, err
	}
	g.order = order
	return g, nil
}

// topoSort runs Kahn's algorithm with a deterministic tie-break (lexical by
// ID) so output is stable across runs, which matters for golden-output tests
// and for `graph` command output a human will read and diff.
func topoSort(nodes map[string]*Node) ([]string, error) {
	indegree := make(map[string]int, len(nodes))
	dependents := make(map[string][]string, len(nodes))
	for id := range nodes {
		indegree[id] = 0
	}
	for id, n := range nodes {
		for _, dep := range n.DependsOn {
			indegree[id]++
			dependents[dep] = append(dependents[dep], id)
		}
	}

	var ready []string
	for id, deg := range indegree {
		if deg == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)

	var order []string
	for len(ready) > 0 {
		sort.Strings(ready)
		next := ready[0]
		ready = ready[1:]
		order = append(order, next)

		for _, dependent := range dependents[next] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				ready = append(ready, dependent)
			}
		}
	}

	if len(order) != len(nodes) {
		var remaining []string
		done := make(map[string]bool, len(order))
		for _, id := range order {
			done[id] = true
		}
		for id := range nodes {
			if !done[id] {
				remaining = append(remaining, id)
			}
		}
		sort.Strings(remaining)
		return nil, &CycleError{Remaining: remaining}
	}
	return order, nil
}

// Node returns the node with the given ID, or nil.
func (g *Graph) Node(id string) *Node { return g.nodes[id] }

// Nodes returns every node, in no particular order.
func (g *Graph) Nodes() []*Node {
	out := make([]*Node, 0, len(g.nodes))
	for _, n := range g.nodes {
		out = append(out, n)
	}
	return out
}

// UpOrder returns node IDs in dependency order: every dependency before its
// dependents.
func (g *Graph) UpOrder() []string {
	return append([]string(nil), g.order...)
}

// DownOrder returns node IDs in reverse dependency order (dependents before
// their dependencies), excluding Tier==foundation / Retain==true nodes
// unless includeRetained is set. Protected nodes are always excluded.
func (g *Graph) DownOrder(includeRetained bool) []string {
	var out []string
	for i := len(g.order) - 1; i >= 0; i-- {
		id := g.order[i]
		n := g.nodes[id]
		if n.Protected {
			continue
		}
		if !includeRetained && (n.Retain || n.Tier == TierFoundation) {
			continue
		}
		out = append(out, id)
	}
	return out
}
