package awscli

import (
	"context"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func TestCallerIdentity_Parses(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("aws", []string{"sts", "get-caller-identity", "--output", "json", "--profile", "eks-prod"},
		runx.Result{Stdout: `{"Account":"123456789012","Arn":"arn:aws:iam::123456789012:role/org-admin","UserId":"AID..."}`}, nil)

	id, err := CallerIdentity(context.Background(), r, "eks-prod")
	if err != nil {
		t.Fatalf("CallerIdentity: %v", err)
	}
	if id.Account != "123456789012" {
		t.Errorf("expected account 123456789012, got %s", id.Account)
	}
}

func TestCallerIdentity_NoCredsIsRealError(t *testing.T) {
	r := runx.NewFakeRunner()
	bad := runx.Result{ExitCode: 253, Stderr: "Unable to locate credentials"}
	r.ExpectExact("aws", []string{"sts", "get-caller-identity", "--output", "json"},
		bad, &runx.ExitError{Result: bad})

	if _, err := CallerIdentity(context.Background(), r, ""); err == nil {
		t.Fatal("expected an error when no credentials are configured")
	}
}

func TestObjectExists_True(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("aws", []string{"s3api", "head-object", "--bucket", "b", "--key", "k"},
		runx.Result{}, nil)

	ok, err := ObjectExists(context.Background(), r, "", "b", "k")
	if err != nil {
		t.Fatalf("ObjectExists: %v", err)
	}
	if !ok {
		t.Error("expected true")
	}
}

func TestObjectExists_FalseOnNotFound(t *testing.T) {
	r := runx.NewFakeRunner()
	bad := runx.Result{ExitCode: 255, Stderr: "An error occurred (404) when calling the HeadObject operation: Not Found"}
	r.ExpectExact("aws", []string{"s3api", "head-object", "--bucket", "b", "--key", "k"},
		bad, &runx.ExitError{Result: bad})

	ok, err := ObjectExists(context.Background(), r, "", "b", "k")
	if err != nil {
		t.Fatalf("ObjectExists: unexpected error %v", err)
	}
	if ok {
		t.Error("expected false for a 404")
	}
}

func TestObjectExists_RealErrorIsNotSwallowed(t *testing.T) {
	r := runx.NewFakeRunner()
	bad := runx.Result{ExitCode: 255, Stderr: "An error occurred (AccessDenied) when calling the HeadObject operation"}
	r.ExpectExact("aws", []string{"s3api", "head-object", "--bucket", "b", "--key", "k"},
		bad, &runx.ExitError{Result: bad})

	if _, err := ObjectExists(context.Background(), r, "", "b", "k"); err == nil {
		t.Fatal("expected AccessDenied to surface as a real error, not a false 'not found'")
	}
}
