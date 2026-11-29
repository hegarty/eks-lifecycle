package terragrunt

import (
	"path/filepath"
	"strings"
)

// TerragruntEnv is set on every plan/apply this program runs. It exists
// because units now run concurrently (orchestrator.runDAG), and also because
// the same invocations must work unattended (a scheduled CodeBuild job, no
// TTY):
//
//   - TG_DEPENDENCY_FETCH_OUTPUT_FROM_STATE: read a `dependency` block's
//     outputs straight from its S3 state object instead of running
//     `terraform init` + `output` inside the dependency's own directory.
//     Without it, two units sharing a dependency (e.g. everything that
//     depends on eks/cluster) initialise that dependency's .terragrunt-cache
//     simultaneously and race ("Required plugins are not installed",
//     "Failed to load state: unexpected end of JSON input" - both seen when
//     running plans in parallel by hand on 2026-11-28). Also much faster.
//   - TG_NON_INTERACTIVE / TF_IN_AUTOMATION: never prompt; trim
//     "next steps" output meant for humans.
var TerragruntEnv = []string{
	"TG_DEPENDENCY_FETCH_OUTPUT_FROM_STATE=true",
	"TG_NON_INTERACTIVE=true",
	"TF_IN_AUTOMATION=1",
}

// unitLabel turns a unit's absolute directory into a short log prefix: the
// path below the first "us-east-1"-style region directory if present,
// otherwise the last three path elements.
func unitLabel(unitDir string) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(unitDir)), "/")
	for i, p := range parts {
		if strings.Count(p, "-") == 2 && (strings.HasPrefix(p, "us-") || strings.HasPrefix(p, "eu-") || strings.HasPrefix(p, "ap-")) {
			return strings.Join(parts[i+1:], "/")
		}
	}
	if len(parts) > 3 {
		parts = parts[len(parts)-3:]
	}
	return strings.Join(parts, "/")
}
