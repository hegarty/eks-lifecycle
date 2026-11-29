// Package terragrunt wraps the installed `terragrunt` binary: discovery of
// the unit graph, and per-unit plan/apply/destroy/output. Every call is a
// single terragrunt invocation with an explicit argument array and working
// directory — never `run-all`, so execution order is always exactly what
// this program's graph computed (independent units may run concurrently;
// see orchestrator.runDAG and TerragruntEnv for the concurrency safeguards).
package terragrunt

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// rawUnit mirrors one element of `terragrunt find --dag --json --dependencies`.
type rawUnit struct {
	Type         string   `json:"type"`
	Path         string   `json:"path"`
	Dependencies []string `json:"dependencies"`
}

// Discover asks Terragrunt itself for the unit graph — no AWS credentials,
// no module-source resolution, no `terragrunt init` required. This is the
// authoritative dependency source; this program never hand-parses HCL
// `dependency` blocks.
func Discover(ctx context.Context, r runx.Runner, repoPath string) ([]tgraph.UnitDep, error) {
	res, err := r.Run(ctx, runx.Cmd{
		Dir:  repoPath,
		Name: "terragrunt",
		Args: []string{"find", "--dag", "--json", "--dependencies", "--working-dir", repoPath},
	})
	if err != nil {
		return nil, fmt.Errorf("terragrunt find: %w", err)
	}

	var raw []rawUnit
	if err := json.Unmarshal([]byte(res.Stdout), &raw); err != nil {
		return nil, fmt.Errorf("parsing `terragrunt find` output: %w", err)
	}

	out := make([]tgraph.UnitDep, 0, len(raw))
	for _, u := range raw {
		if u.Type != "unit" {
			continue
		}
		deps := append([]string(nil), u.Dependencies...)

		// `terragrunt find --dependencies` (0.77) reports only `dependency`
		// blocks - ordering-only `dependencies { paths = [...] }` blocks are
		// silently missing. A sequential run got away with that by luck of
		// lexical order; a parallel run would race. Merge them in ourselves.
		extra, err := DependenciesBlockPaths(repoPath, u.Path)
		if err != nil {
			return nil, err
		}
		deps = appendUnique(deps, extra...)

		out = append(out, tgraph.UnitDep{Path: u.Path, Dependencies: deps})
	}
	return out, nil
}

var (
	dependenciesBlockRe = regexp.MustCompile(`(?ms)^\s*dependencies\s*\{(.*?)^\s*\}`)
	pathsListRe         = regexp.MustCompile(`(?s)paths\s*=\s*\[(.*?)\]`)
	quotedRe            = regexp.MustCompile(`"([^"]+)"`)
)

// DependenciesBlockPaths returns the repo-relative unit paths listed in a
// unit's `dependencies { paths = [...] }` block (empty if it has none).
// Paths in the block are relative to the unit's own directory.
//
// A light regex over this repo's own consistently-authored HCL, not a
// general parser - the same trade-off as ReadModuleRef. Comments inside the
// block containing quoted strings would confuse it; this repo has none.
func DependenciesBlockPaths(repoPath, unitPath string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(repoPath, unitPath, "terragrunt.hcl"))
	if err != nil {
		return nil, fmt.Errorf("reading %s/terragrunt.hcl: %w", unitPath, err)
	}
	block := dependenciesBlockRe.FindSubmatch(data)
	if block == nil {
		return nil, nil
	}
	list := pathsListRe.FindSubmatch(block[1])
	if list == nil {
		return nil, nil
	}
	var out []string
	for _, m := range quotedRe.FindAllSubmatch(list[1], -1) {
		rel := filepath.Clean(filepath.Join(unitPath, string(m[1])))
		out = append(out, filepath.ToSlash(rel))
	}
	return out, nil
}

func appendUnique(dst []string, items ...string) []string {
	seen := make(map[string]bool, len(dst))
	for _, d := range dst {
		seen[d] = true
	}
	for _, it := range items {
		if !seen[it] {
			seen[it] = true
			dst = append(dst, it)
		}
	}
	return dst
}
