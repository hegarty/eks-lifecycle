package terragrunt

import (
	"context"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func TestPlan_NoChanges(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("terragrunt",
		[]string{"plan", "-detailed-exitcode", "-no-color", "-input=false", "-out=/tmp/x.plan"},
		runx.Result{ExitCode: 0, Stdout: "no changes"}, nil)

	res, err := Plan(context.Background(), r, "/unit", "/tmp/x.plan", false)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if res.HasChanges {
		t.Error("expected HasChanges=false for exit code 0")
	}
}

func TestPlan_HasChanges(t *testing.T) {
	r := runx.NewFakeRunner()
	want := runx.Result{ExitCode: 2, Stdout: "1 to add"}
	r.ExpectExact("terragrunt",
		[]string{"plan", "-detailed-exitcode", "-no-color", "-input=false", "-out=/tmp/x.plan"},
		want, &runx.ExitError{Result: want})

	res, err := Plan(context.Background(), r, "/unit", "/tmp/x.plan", false)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !res.HasChanges {
		t.Error("expected HasChanges=true for exit code 2")
	}
}

func TestPlan_DestroyAddsFlag(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("terragrunt",
		[]string{"plan", "-detailed-exitcode", "-no-color", "-input=false", "-out=/tmp/x.plan", "-destroy"},
		runx.Result{ExitCode: 0}, nil)

	if _, err := Plan(context.Background(), r, "/unit", "/tmp/x.plan", true); err != nil {
		t.Fatalf("Plan(destroy): %v", err)
	}
}

func TestPlan_RealErrorPropagates(t *testing.T) {
	r := runx.NewFakeRunner()
	bad := runx.Result{ExitCode: 1, Stderr: "Error: unauthorized"}
	r.ExpectExact("terragrunt",
		[]string{"plan", "-detailed-exitcode", "-no-color", "-input=false", "-out=/tmp/x.plan"},
		bad, &runx.ExitError{Result: bad})

	if _, err := Plan(context.Background(), r, "/unit", "/tmp/x.plan", false); err == nil {
		t.Fatal("expected an error for exit code 1")
	}
}

func TestApply_UsesSavedPlanFile(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("terragrunt",
		[]string{"apply", "-no-color", "-input=false", "-auto-approve", "/tmp/x.plan"},
		runx.Result{ExitCode: 0}, nil)

	if err := Apply(context.Background(), r, "/unit", "/tmp/x.plan"); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

func TestOutput_FlattensValues(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("terragrunt", []string{"output", "-json"},
		runx.Result{ExitCode: 0, Stdout: `{"vpc_id":{"value":"vpc-123","type":"string"}}`}, nil)

	out, err := Output(context.Background(), r, "/unit")
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	if out["vpc_id"] != "vpc-123" {
		t.Errorf("expected vpc_id=vpc-123, got %v", out["vpc_id"])
	}
}
