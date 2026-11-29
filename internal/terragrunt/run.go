package terragrunt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

// PlanResult is the outcome of a single unit's `terragrunt plan`.
type PlanResult struct {
	HasChanges bool
	PlanFile   string
	Stdout     string
}

// Plan runs `terragrunt plan -detailed-exitcode -out=<outFile>` (adding
// `-destroy` for a teardown plan) in unitDir. Exit code 0 means no changes,
// 2 means changes are planned (both are success, distinguished by
// HasChanges); any other exit code is a real planning error.
//
// This always writes a saved plan file — `up`/`down` apply exactly that
// file, never a fresh unreviewed plan, so the applied change always
// corresponds to what was reviewed.
func Plan(ctx context.Context, r runx.Runner, unitDir, outFile string, destroy bool) (PlanResult, error) {
	args := []string{"plan", "-detailed-exitcode", "-no-color", "-input=false", "-out=" + outFile}
	if destroy {
		args = append(args, "-destroy")
	}
	res, err := r.Run(ctx, runx.Cmd{Dir: unitDir, Name: "terragrunt", Args: args, Stream: true, Env: TerragruntEnv, Prefix: unitLabel(unitDir)})
	if err == nil {
		return PlanResult{HasChanges: false, PlanFile: outFile, Stdout: res.Stdout}, nil
	}

	var exitErr *runx.ExitError
	if errors.As(err, &exitErr) && exitErr.Result.ExitCode == 2 {
		return PlanResult{HasChanges: true, PlanFile: outFile, Stdout: exitErr.Result.Stdout}, nil
	}
	return PlanResult{}, fmt.Errorf("terragrunt plan in %s: %w", unitDir, err)
}

// Apply applies a previously saved plan file (from Plan) — the only form of
// apply this program ever runs, so the applied change always matches the
// reviewed plan. Works identically for a destroy plan: the plan file already
// encodes destroy actions, so there is no separate "destroy apply" call.
func Apply(ctx context.Context, r runx.Runner, unitDir, planFile string) error {
	_, err := r.Run(ctx, runx.Cmd{
		Dir:    unitDir,
		Name:   "terragrunt",
		Args:   []string{"apply", "-no-color", "-input=false", "-auto-approve", planFile},
		Stream: true,
		Env:    TerragruntEnv,
		Prefix: unitLabel(unitDir),
	})
	if err != nil {
		return fmt.Errorf("terragrunt apply in %s: %w", unitDir, err)
	}
	return nil
}

// Output runs `terragrunt output -json` in unitDir and returns the flattened
// value map (dropping Terraform's {value, type, sensitive} wrapper).
func Output(ctx context.Context, r runx.Runner, unitDir string) (map[string]any, error) {
	res, err := r.Run(ctx, runx.Cmd{Dir: unitDir, Name: "terragrunt", Args: []string{"output", "-json"}})
	if err != nil {
		return nil, fmt.Errorf("terragrunt output in %s: %w", unitDir, err)
	}

	var raw map[string]struct {
		Value any `json:"value"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &raw); err != nil {
		return nil, fmt.Errorf("parsing terragrunt output in %s: %w", unitDir, err)
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v.Value
	}
	return out, nil
}
