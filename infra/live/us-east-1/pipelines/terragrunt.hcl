locals {
  module_path    = "eks_lifecycle/pipelines"
  module_version = "v1.2.0"
}

include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}

terraform {
  source = format(include.root.locals.module_source, "${local.module_path}?ref=${local.module_path}/${local.module_version}")
}

dependency "runner_image" {
  config_path = "../runner_image"
}

# The up/down pipelines. Schedules are created DISABLED - enable them
# deliberately with schedules_enabled = true (and review the times; they
# are UTC). Failure alerts go to an SNS topic; to subscribe an email
# without committing it, export TF_VAR_alert_email before applying.
inputs = {
  runner_repository_name = dependency.runner_image.outputs.repository_name
  runner_repository_arn  = dependency.runner_image.outputs.repository_arn
  runner_repository_url  = dependency.runner_image.outputs.repository_url

  schedules_enabled = false

  # 16 units at once (default 8): with providers served from the runner
  # image's local mirror, units no longer compete for download bandwidth,
  # so more of the graph can genuinely run in parallel. LARGE (8 vCPU,
  # 15 GB) because 16 Terraform processes with the AWS provider loaded can
  # exceed MEDIUM's 7 GB. Platform builds only; the others stay SMALL.
  parallelism           = 16
  platform_compute_type = "BUILD_GENERAL1_LARGE"

  # Retained data buckets (tier: foundation in lifecycle.yaml): the platform
  # role may never delete their objects. Keep in step with lifecycle.yaml.
  protected_bucket_names = [
    "commerce-intel-raw-archive-868150784168",
    "commerce-intel-shop-backups-868150784168",
    "commerce-intel-lambda-artifacts-868150784168",
  ]
}
