locals {
  module_path    = "eks_lifecycle/pipelines"
  module_version = "v1.0.0"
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
}
