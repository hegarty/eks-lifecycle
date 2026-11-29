package terragrunt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDependenciesBlockPaths(t *testing.T) {
	repo := t.TempDir()
	unit := "us-east-1/eks/addons/otel_agent"
	if err := os.MkdirAll(filepath.Join(repo, unit), 0o755); err != nil {
		t.Fatal(err)
	}
	hcl := `locals {
  module_path = "eks/addons/helm"
}

dependency "cluster" {
  config_path = "../../cluster"
}

# Ordering only.
dependencies {
  paths = [
    "../../logging/pod_identity/otel_agent",
    "../loki",
  ]
}

inputs = {
  x = "y"
}
`
	if err := os.WriteFile(filepath.Join(repo, unit, "terragrunt.hcl"), []byte(hcl), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := DependenciesBlockPaths(repo, unit)
	if err != nil {
		t.Fatalf("DependenciesBlockPaths: %v", err)
	}
	want := []string{"us-east-1/eks/logging/pod_identity/otel_agent", "us-east-1/eks/addons/loki"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestDependenciesBlockPaths_NoBlock(t *testing.T) {
	repo := t.TempDir()
	unit := "u"
	_ = os.MkdirAll(filepath.Join(repo, unit), 0o755)
	_ = os.WriteFile(filepath.Join(repo, unit, "terragrunt.hcl"), []byte(`dependency "x" { config_path = "../x" }`), 0o644)

	got, err := DependenciesBlockPaths(repo, unit)
	if err != nil || len(got) != 0 {
		t.Errorf("expected no paths and no error, got %v, %v", got, err)
	}
}
