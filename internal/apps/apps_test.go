package apps

import (
	"context"
	"errors"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func TestDeploy_NotDeployableAppIsSkippedNotFailed(t *testing.T) {
	a := App{Name: "shop-ingestor", Status: "not_ready"}
	if a.Deployable() {
		t.Fatal("expected a not_ready app with no Deploy command to be non-deployable")
	}
	err := Deploy(context.Background(), runx.NewFakeRunner(), a)
	if !errors.Is(err, ErrNotDeployable) {
		t.Fatalf("expected ErrNotDeployable, got %v", err)
	}
}

func TestDeploy_RunsConfiguredCommandInRepoPath(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("helm", []string{"upgrade", "--install", "example", "./chart", "-n", "example", "--wait"},
		runx.Result{}, nil)

	a := App{
		Name:     "example-app",
		RepoPath: "/repo/example",
		Deploy:   []string{"helm", "upgrade", "--install", "example", "./chart", "-n", "example", "--wait"},
	}
	if err := Deploy(context.Background(), r, a); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	calls := r.Calls()
	if len(calls) != 1 || calls[0].Dir != "/repo/example" {
		t.Fatalf("expected one call in /repo/example, got %v", calls)
	}
}

func TestGraphSpecs_TranslatesAppNameDependencies(t *testing.T) {
	entries := []config.AppEntry{
		{Name: "shop-ingestor", DependsOnInfra: []string{"workloads/pod_identity/ingestor"}},
		{Name: "shop-analytics", DependsOnApps: []string{"shop-ingestor"}},
	}
	specs := GraphSpecs(FromConfig(entries))
	if len(specs) != 2 {
		t.Fatalf("expected 2 specs, got %d", len(specs))
	}
	var analytics tgraphSpecByID
	for _, s := range specs {
		if s.ID == "app:shop-analytics" {
			analytics.found = true
			analytics.deps = s.DependsOnApps
		}
	}
	if !analytics.found {
		t.Fatal("expected a spec for app:shop-analytics")
	}
	if len(analytics.deps) != 1 || analytics.deps[0] != "app:shop-ingestor" {
		t.Errorf("expected shop-analytics to depend on app:shop-ingestor, got %v", analytics.deps)
	}
}

type tgraphSpecByID struct {
	found bool
	deps  []string
}
