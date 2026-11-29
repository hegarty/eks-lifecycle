# Terragrunt root for eks-lifecycle's OWN infrastructure: the runner image
# build and the up/down CodePipelines. Deliberately separate from the
# eks-prod repo's units - eks-lifecycle `down` never discovers or destroys
# these, so the pipelines always outlive the cluster they manage.
#
# Applied by a human with admin credentials, never by the pipelines
# themselves (they cannot modify their own definitions or roles - see
# the guardrails in hegarty/terraform's eks_lifecycle/pipelines module).
#
# Nothing here is secret: the account ID and resource names are already
# public in hegarty/eks-prod. Never add credentials, tokens or email
# addresses to this tree (pass alert_email via TF_VAR_alert_email).

locals {
  account_name = "eks-prod"
  account_id   = "868150784168"
  aws_region   = "us-east-1"

  # Modules live in the central hegarty/terraform repo, consumed by tag
  # (`<module-path>/vX.Y.Z`), same convention as hegarty/eks-prod. HTTPS,
  # not SSH: the repo is public, so no credentials are needed anywhere.
  # $MODULE_SOURCE (a local checkout) overrides it for local iteration.
  remote_source = "git::https://github.com/hegarty/terraform.git"
  module_source = get_env("MODULE_SOURCE", "") != "" ? "${get_env("MODULE_SOURCE")}/%s" : "${local.remote_source}//%s"
}

generate "provider" {
  path      = "provider.tf"
  if_exists = "overwrite_terragrunt"
  contents  = <<EOF
provider "aws" {
  region              = "${local.aws_region}"
  allowed_account_ids = ["${local.account_id}"]

  default_tags {
    tags = {
      managed-by = "terraform"
      repo       = "hegarty/eks-lifecycle"
      component  = "eks-lifecycle-automation"
    }
  }
}
EOF
}

# Same state bucket/lock table as eks-prod (one per account), under its own
# key prefix so the two never collide.
remote_state {
  backend = "s3"
  config = {
    encrypt        = true
    bucket         = "tf-state-${local.account_name}-${local.account_id}-${local.aws_region}"
    key            = "eks-lifecycle/${path_relative_to_include()}/tf.tfstate"
    region         = local.aws_region
    dynamodb_table = "tf-locks"
  }
  generate = {
    path      = "backend.tf"
    if_exists = "overwrite_terragrunt"
  }
}

inputs = {
  account_id = local.account_id
  aws_region = local.aws_region
}
