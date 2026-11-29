include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "${get_repo_root()}/infra/modules/pipelines"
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
