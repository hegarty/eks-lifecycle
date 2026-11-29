package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lifecycle.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}
	return path
}

const minimalValidYAML = `
version: 1
infra:
  repo_path: /repo
  aws:
    account_id: "123456789012"
    region: us-east-1
confirmation:
  destroy_phrase: eks-prod
`

func alwaysExists(string) bool { return true }
func neverExists(string) bool  { return false }

func TestLoad_ParsesAndDefaults(t *testing.T) {
	path := writeTemp(t, `
version: 1
infra:
  repo_path: /repo
  aws:
    account_id: "123456789012"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Infra.AWS.Region != "us-east-1" {
		t.Errorf("expected default region us-east-1, got %q", cfg.Infra.AWS.Region)
	}
	if cfg.Confirmation.DestroyPhrase == "" {
		t.Error("expected a default destroy_phrase")
	}
	if cfg.Lock.Dir == "" {
		t.Error("expected a default lock dir")
	}
}

func TestValidate_MinimalConfigIsClean(t *testing.T) {
	cfg, err := Load(writeTemp(t, minimalValidYAML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if errs := cfg.Validate(alwaysExists); len(errs) != 0 {
		t.Errorf("expected no validation errors, got %v", errs)
	}
}

func TestValidate_MissingRepoPathIsReported(t *testing.T) {
	cfg, err := Load(writeTemp(t, minimalValidYAML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	errs := cfg.Validate(neverExists)
	if len(errs) == 0 {
		t.Fatal("expected validation errors when repo_path does not exist")
	}
}

func TestValidate_BadAccountIDIsReported(t *testing.T) {
	cfg, err := Load(writeTemp(t, `
version: 1
infra:
  repo_path: /repo
  aws:
    account_id: "not-an-account-id"
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	errs := cfg.Validate(alwaysExists)
	if len(errs) == 0 {
		t.Fatal("expected a validation error for a non-numeric account id")
	}
}

func TestValidate_RetainWithoutReasonIsReported(t *testing.T) {
	cfg, err := Load(writeTemp(t, `
version: 1
infra:
  repo_path: /repo
  aws:
    account_id: "123456789012"
  overrides:
    - path: networking/vpc
      tier: foundation
      retain: true
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	errs := cfg.Validate(alwaysExists)
	if len(errs) == 0 {
		t.Fatal("expected a validation error for retain=true without retain_reason")
	}
}

func TestValidate_ReadyAppWithoutDeployIsReported(t *testing.T) {
	cfg, err := Load(writeTemp(t, `
version: 1
infra:
  repo_path: /repo
  aws:
    account_id: "123456789012"
applications:
  - name: shop-ingestor
    status: ready
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	errs := cfg.Validate(alwaysExists)
	if len(errs) == 0 {
		t.Fatal("expected a validation error for status=ready with no deploy command")
	}
}

func TestAWSSpec_StateBucketAndKey(t *testing.T) {
	a := AWSSpec{AccountName: "eks-prod", AccountID: "123456789012", Region: "us-east-1"}
	if got, want := a.StateBucket(), "tf-state-eks-prod-123456789012-us-east-1"; got != want {
		t.Errorf("StateBucket() = %q, want %q", got, want)
	}
	if got, want := StateKey("us-east-1/networking/vpc"), "us-east-1/networking/vpc/tf.tfstate"; got != want {
		t.Errorf("StateKey() = %q, want %q", got, want)
	}
}

func TestValidate_NotReadyAppNeedsNoDeployCommand(t *testing.T) {
	cfg, err := Load(writeTemp(t, `
version: 1
infra:
  repo_path: /repo
  aws:
    account_id: "123456789012"
applications:
  - name: shop-ingestor
    repo_path: /repo-shop-ingestor
    status: not_ready
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if errs := cfg.Validate(alwaysExists); len(errs) != 0 {
		t.Errorf("expected a not_ready app with no deploy command to validate cleanly, got %v", errs)
	}
}
