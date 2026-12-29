package terragrunt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsSecretsManagerUnit(t *testing.T) {
	write := func(module string) string {
		dir := t.TempDir()
		hcl := "locals {\n  module_path    = \"" + module + "\"\n  module_version = \"v1.0.0\"\n}\n"
		if err := os.WriteFile(filepath.Join(dir, "terragrunt.hcl"), []byte(hcl), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if !IsSecretsManagerUnit(write("secrets-manager")) {
		t.Error("a secrets-manager unit must be detected")
	}
	if IsSecretsManagerUnit(write("pod-identity")) {
		t.Error("a pod-identity unit is not a secret")
	}
	if IsSecretsManagerUnit(t.TempDir()) {
		t.Error("a directory without terragrunt.hcl is not a secret")
	}
}
