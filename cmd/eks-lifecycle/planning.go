package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// planManifest is what `plan up`/`plan down` writes to disk and what
// `up --plan DIR`/`down --plan DIR` later reads back. Its presence — and
// the RepoCommit match check in loadPlanManifest — is what makes "apply
// exactly what was reviewed" an enforced property instead of a convention.
type planManifest struct {
	Direction   string        `json:"direction"` // "up" | "down"
	GeneratedAt time.Time     `json:"generated_at"`
	RepoPath    string        `json:"repo_path"`
	RepoCommit  string        `json:"repo_commit"`
	Units       []plannedUnit `json:"units"`
}

type plannedUnit struct {
	ID         string `json:"id"`
	HasChanges bool   `json:"has_changes"`
	PlanFile   string `json:"plan_file"`
}

const planManifestFile = "plan-manifest.json"

// generatePlan runs `terragrunt plan` for every Terragrunt-unit node in the
// given order (manifest steps and applications have no Terraform plan to
// save; their "preview" is the dry-run path `up --dry-run`/`down --dry-run`
// exercises instead) and writes a planManifest to planDir.
func generatePlan(ctx context.Context, cfg *config.Config, runner runx.Runner, g *tgraph.Graph, direction string, includeRetained bool, planDir string) (planManifest, error) {
	var order []string
	if direction == "down" {
		order = g.DownOrder(includeRetained)
	} else {
		order = g.UpOrder()
	}

	units := &terragruntUnitExecutor{repoPath: cfg.Infra.RepoPath, planDir: planDir, runner: runner}
	m := planManifest{
		Direction:   direction,
		GeneratedAt: time.Now(),
		RepoPath:    cfg.Infra.RepoPath,
		RepoCommit:  gitCommit(ctx, runner, cfg.Infra.RepoPath),
	}

	for _, id := range order {
		node := g.Node(id)
		if node.Kind != tgraph.KindUnit {
			continue
		}
		outcome, err := units.Plan(ctx, id, direction == "down")
		if err != nil {
			return m, fmt.Errorf("planning %s: %w", id, err)
		}
		m.Units = append(m.Units, plannedUnit{ID: id, HasChanges: outcome.HasChanges, PlanFile: outcome.PlanFile})
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return m, fmt.Errorf("encoding plan manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(planDir, planManifestFile), data, 0o644); err != nil {
		return m, fmt.Errorf("writing plan manifest: %w", err)
	}
	return m, nil
}

// loadPlanManifest reads back a previously saved plan and verifies it still
// corresponds to the repo's current commit — the enforcement behind "apply
// exactly what was reviewed, not a fresh unreviewed recomputation".
func loadPlanManifest(ctx context.Context, runner runx.Runner, planDir, repoPath, wantDirection string) (planManifest, error) {
	data, err := os.ReadFile(filepath.Join(planDir, planManifestFile))
	if err != nil {
		return planManifest{}, fmt.Errorf("reading plan manifest in %s: %w", planDir, err)
	}
	var m planManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return planManifest{}, fmt.Errorf("parsing plan manifest in %s: %w", planDir, err)
	}
	if m.Direction != wantDirection {
		return planManifest{}, fmt.Errorf("plan in %s was generated for %q, not %q", planDir, m.Direction, wantDirection)
	}
	current := gitCommit(ctx, runner, repoPath)
	if m.RepoCommit != "" && current != "" && m.RepoCommit != current {
		return planManifest{}, fmt.Errorf("plan in %s was generated at commit %s, but %s is now at %s — re-run `plan %s`",
			planDir, m.RepoCommit, repoPath, current, wantDirection)
	}
	return m, nil
}

func (m planManifest) byUnit() map[string]plannedUnit {
	out := make(map[string]plannedUnit, len(m.Units))
	for _, u := range m.Units {
		out[u.ID] = u
	}
	return out
}

func gitCommit(ctx context.Context, runner runx.Runner, repoPath string) string {
	res, err := runner.Run(ctx, runx.Cmd{Dir: repoPath, Name: "git", Args: []string{"rev-parse", "HEAD"}})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}
