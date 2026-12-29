package terragrunt

import (
	"fmt"
	"os"
	"regexp"
)

// ModuleRef is the module_path/module_version pair every unit in this repo
// declares in its `locals` block (its own convention, consistently applied —
// see docs/terraform-versioning.md), used to resolve the git tag or
// local-checkout directory that `terraform { source = ... }` needs.
type ModuleRef struct {
	Path    string
	Version string
}

var (
	modulePathRe    = regexp.MustCompile(`module_path\s*=\s*"([^"]+)"`)
	moduleVersionRe = regexp.MustCompile(`module_version\s*=\s*"([^"]+)"`)
)

// ReadModuleRef extracts a unit's module_path/module_version by scanning its
// terragrunt.hcl — a lightweight convention check, not a general HCL parser,
// which is acceptable because this is this program's own repo's own
// consistent authoring convention, not arbitrary third-party HCL.
func ReadModuleRef(unitDir string) (ModuleRef, error) {
	data, err := os.ReadFile(unitDir + "/terragrunt.hcl")
	if err != nil {
		return ModuleRef{}, fmt.Errorf("reading %s/terragrunt.hcl: %w", unitDir, err)
	}
	pathMatch := modulePathRe.FindSubmatch(data)
	versionMatch := moduleVersionRe.FindSubmatch(data)
	if pathMatch == nil || versionMatch == nil {
		return ModuleRef{}, fmt.Errorf("%s/terragrunt.hcl: could not find module_path/module_version locals", unitDir)
	}
	return ModuleRef{Path: string(pathMatch[1]), Version: string(versionMatch[1])}, nil
}

// SecretsManagerModule is the module every Secrets Manager unit uses.
const SecretsManagerModule = "secrets-manager"

// IsSecretsManagerUnit reports whether the unit in unitDir manages a Secrets
// Manager secret. Such units are never destroyed by this tool: their values
// are populated out of band and can't be recreated by re-applying Terraform
// (the platform role also has an explicit deny on secretsmanager:DeleteSecret).
// A unit whose module can't be read is treated as not a secret; discovery
// already failed loudly for a missing terragrunt.hcl.
func IsSecretsManagerUnit(unitDir string) bool {
	return UsesModule(unitDir, SecretsManagerModule)
}

// PodIdentityModule is the module every EKS Pod Identity unit uses.
const PodIdentityModule = "eks/pod_identity"

// UsesModule reports whether the unit in unitDir uses the module at
// modulePath (false if its terragrunt.hcl can't be read).
func UsesModule(unitDir, modulePath string) bool {
	ref, err := ReadModuleRef(unitDir)
	return err == nil && ref.Path == modulePath
}
