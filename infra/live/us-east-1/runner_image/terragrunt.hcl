locals {
  module_path    = "eks_lifecycle/runner_image"
  module_version = "v1.0.0"
}

include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}

terraform {
  source = format(include.root.locals.module_source, "${local.module_path}?ref=${local.module_path}/${local.module_version}")
}

# Builds from this public repository's `main` branch (protected by
# hegarty/github_policy-as-code rulesets: PRs, signed commits, required
# TruffleHog + CI). Start a build after a change merges:
#   aws codebuild start-build --project-name eks-lifecycle-runner-image
inputs = {}
