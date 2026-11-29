include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "${get_repo_root()}/infra/modules/runner_image"
}

# Builds from this public repository's `main` branch (protected by
# hegarty/github_policy-as-code rulesets: PRs, signed commits, required
# TruffleHog + CI). Start a build after a change merges:
#   aws codebuild start-build --project-name eks-lifecycle-runner-image
inputs = {}
