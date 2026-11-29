# The eks-lifecycle up/down CodePipelines.
#
#   up:   Source(runner image) -> PlatformUp -> AppsUp(placeholder) -> VerifyUp
#   down: Source(runner image) -> AppsDown(placeholder) -> PlatformDown -> VerifyDown
#
# Security model (this repository is PUBLIC - see SECURITY.md):
#   - What runs with admin rights is fixed by `terraform apply` of this
#     module (inline buildspecs) + the runner image built from `main`. Nothing
#     is taken from a branch, a pull request, or a webhook. There are no
#     webhooks, and the pipelines' source is the runner image in ECR - pushing
#     an image does NOT start a pipeline (no source-change rule is created).
#   - Pipelines start only by schedule (EventBridge, disabled by default) or
#     an explicit StartPipelineExecution by an AWS principal allowed to.
#   - The platform role has broad rights (it builds/destroys a cluster, IAM
#     roles, NAT, ...) but an explicit-deny guardrail it cannot remove:
#     no identity-plane changes, no destroying retained data, no changes to
#     the automation itself, no other regions.
#   - Apps and verify stages use a separate read-only role.
#   - No secrets anywhere: GitHub repos are public (cloned over HTTPS, no
#     token); AWS credentials are the CodeBuild roles'.

data "aws_partition" "current" {}

locals {
  p          = var.name_prefix
  arn_prefix = "arn:${data.aws_partition.current.partition}"

  # CodeBuild projects: role, size, timeout, buildspec commands.
  projects = {
    platform-up = {
      role    = "platform"
      compute = "BUILD_GENERAL1_MEDIUM"
      timeout = var.platform_timeout_minutes
      desc    = "eks-lifecycle up: build the platform (cluster, nodes, NAT, add-ons)"
      commands = [
        "eks-lifecycle up --yes",
      ]
    }
    platform-down = {
      role    = "platform"
      compute = "BUILD_GENERAL1_MEDIUM"
      timeout = var.platform_timeout_minutes
      desc    = "eks-lifecycle down: tear down the platform, keep retained data"
      commands = [
        "eks-lifecycle down --non-interactive --confirm \"$DESTROY_PHRASE\"",
      ]
    }
    apps-up = {
      role     = "readonly"
      compute  = "BUILD_GENERAL1_SMALL"
      timeout  = 30
      desc     = "Apps (placeholder): will wait for Flux to converge the applications"
      commands = ["/opt/eks-lifecycle/scripts/apps.sh up"]
    }
    apps-down = {
      role     = "readonly"
      compute  = "BUILD_GENERAL1_SMALL"
      timeout  = 30
      desc     = "Apps (placeholder): will suspend Flux and prune the applications before teardown"
      commands = ["/opt/eks-lifecycle/scripts/apps.sh down"]
    }
    verify-up = {
      role     = "readonly"
      compute  = "BUILD_GENERAL1_SMALL"
      timeout  = 30
      desc     = "Verify the platform is up and every persistent volume re-attached"
      commands = ["/opt/eks-lifecycle/scripts/verify-up.sh"]
    }
    verify-down = {
      role     = "readonly"
      compute  = "BUILD_GENERAL1_SMALL"
      timeout  = 30
      desc     = "Verify the teardown removed cluster/NAT/EC2 and kept every persistent volume"
      commands = ["/opt/eks-lifecycle/scripts/verify-down.sh"]
    }
  }

  platform_pre_build = [
    "git clone --depth 1 --branch \"$EKS_PROD_REF\" \"$EKS_PROD_REPO_URL\" \"$EKS_LIFECYCLE_REPO\"",
    "git -C \"$EKS_LIFECYCLE_REPO\" log -1 --format='eks-prod at %H (%s)'",
  ]

  project_arn_pattern  = "${local.arn_prefix}:codebuild:${var.aws_region}:${var.account_id}:project/${local.p}-*"
  pipeline_arn_pattern = "${local.arn_prefix}:codepipeline:${var.aws_region}:${var.account_id}:${local.p}-*"
}

# --- Artifact store ----------------------------------------------------------

resource "aws_s3_bucket" "artifacts" {
  bucket = "${local.p}-pipeline-artifacts-${var.account_id}-${var.aws_region}"
}

resource "aws_s3_bucket_ownership_controls" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_public_access_block" "artifacts" {
  bucket                  = aws_s3_bucket.artifacts.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_lifecycle_configuration" "artifacts" {
  bucket = aws_s3_bucket.artifacts.id
  rule {
    id     = "expire-artifacts"
    status = "Enabled"
    filter {}
    expiration {
      days = 30
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }
}

data "aws_iam_policy_document" "artifacts_tls_only" {
  statement {
    sid     = "DenyInsecureTransport"
    effect  = "Deny"
    actions = ["s3:*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    resources = [aws_s3_bucket.artifacts.arn, "${aws_s3_bucket.artifacts.arn}/*"]
    condition {
      test     = "Bool"
      variable = "aws:SecureTransport"
      values   = ["false"]
    }
  }
}

resource "aws_s3_bucket_policy" "artifacts" {
  bucket     = aws_s3_bucket.artifacts.id
  policy     = data.aws_iam_policy_document.artifacts_tls_only.json
  depends_on = [aws_s3_bucket_public_access_block.artifacts]
}

# --- CodeBuild roles ---------------------------------------------------------

# Only this account's eks-lifecycle CodeBuild projects can assume these roles.
data "aws_iam_policy_document" "codebuild_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["codebuild.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [var.account_id]
    }
    condition {
      test     = "ArnLike"
      variable = "aws:SourceArn"
      values   = [local.project_arn_pattern]
    }
  }
}

# Platform role: runs `eks-lifecycle up/down`, which creates and destroys an
# EKS cluster, node groups, IAM roles/policies, NAT, security groups, Helm
# releases, ... - a footprint too wide and too changeable to enumerate
# safely, so AdministratorAccess bounded by explicit denies (below). The
# role name is referenced by eks-prod's access_entries/automation unit.
resource "aws_iam_role" "platform" {
  name                 = "${local.p}-platform"
  assume_role_policy   = data.aws_iam_policy_document.codebuild_assume.json
  max_session_duration = 14400
}

resource "aws_iam_role_policy_attachment" "platform_admin" {
  role       = aws_iam_role.platform.name
  policy_arn = "${local.arn_prefix}:iam::aws:policy/AdministratorAccess"
}

# Explicit denies always win over the Allow above.
data "aws_iam_policy_document" "platform_guardrails" {
  statement {
    sid    = "NoIdentityPlaneChanges"
    effect = "Deny"
    actions = [
      "iam:CreateUser", "iam:CreateAccessKey", "iam:CreateLoginProfile", "iam:UpdateLoginProfile",
      "iam:AttachUserPolicy", "iam:PutUserPolicy", "iam:AddUserToGroup", "iam:CreateServiceSpecificCredential",
      "iam:CreateOpenIDConnectProvider", "iam:UpdateOpenIDConnectProviderThumbprint", "iam:CreateSAMLProvider", "iam:UpdateSAMLProvider",
      "organizations:*", "account:*", "sso:*", "sso-directory:*", "identitystore:*",
    ]
    resources = ["*"]
  }

  statement {
    sid     = "NoChangesToTheAutomationItself"
    effect  = "Deny"
    actions = ["iam:*"]
    resources = [
      "${local.arn_prefix}:iam::${var.account_id}:role/${local.p}-*",
      "${local.arn_prefix}:iam::${var.account_id}:policy/${local.p}-*",
    ]
  }
  statement {
    sid    = "NoChangesToTheAutomationItselfNonIam"
    effect = "Deny"
    actions = [
      "codebuild:CreateProject", "codebuild:UpdateProject", "codebuild:DeleteProject",
      "codepipeline:CreatePipeline", "codepipeline:UpdatePipeline", "codepipeline:DeletePipeline",
      "ecr:PutImage", "ecr:BatchDeleteImage", "ecr:DeleteRepository", "ecr:SetRepositoryPolicy",
      "ecr:PutLifecyclePolicy", "ecr:PutImageTagMutability",
      "events:PutRule", "events:PutTargets", "events:DeleteRule", "events:RemoveTargets",
      "events:EnableRule", "events:DisableRule",
      "s3:DeleteBucket", "s3:PutBucketPolicy", "s3:DeleteBucketPolicy",
    ]
    resources = [
      local.project_arn_pattern,
      local.pipeline_arn_pattern,
      var.runner_repository_arn,
      "${local.arn_prefix}:events:${var.aws_region}:${var.account_id}:rule/${local.p}-*",
      aws_s3_bucket.artifacts.arn,
    ]
  }

  statement {
    sid       = "NeverDeletePersistentVolumes"
    effect    = "Deny"
    actions   = ["ec2:DeleteVolume", "ec2:DeleteSnapshot"]
    resources = ["*"]
    condition {
      test     = "StringEquals"
      variable = "ec2:ResourceTag/persistent"
      values   = ["true"]
    }
  }
  statement {
    sid    = "NeverDeleteRetainedData"
    effect = "Deny"
    actions = [
      "rds:DeleteDBInstance", "rds:DeleteDBCluster", "rds:DeleteDBSnapshot", "rds:DeleteDBClusterSnapshot",
      "s3:DeleteBucket", "dynamodb:DeleteTable", "secretsmanager:DeleteSecret",
      "ecr:DeleteRepository", "kms:ScheduleKeyDeletion", "kms:DisableKey",
    ]
    resources = ["*"]
  }

  statement {
    sid       = "ThisRegionOnly"
    effect    = "Deny"
    resources = ["*"]
    not_actions = [
      "iam:*", "sts:*", "route53:*", "cloudfront:*", "budgets:*", "ce:*",
      "support:*", "health:*", "pricing:*", "ecr-public:*",
    ]
    condition {
      test     = "StringNotEquals"
      variable = "aws:RequestedRegion"
      values   = [var.aws_region]
    }
  }
}

resource "aws_iam_role_policy" "platform_guardrails" {
  name   = "${local.p}-platform-guardrails"
  role   = aws_iam_role.platform.id
  policy = data.aws_iam_policy_document.platform_guardrails.json
}

# Read-only role for the apps (placeholder) and verify stages. Deliberately
# NOT the AWS ReadOnlyAccess managed policy: that allows s3:GetObject on
# every bucket - including Terraform state, which contains secret values.
resource "aws_iam_role" "readonly" {
  name               = "${local.p}-readonly"
  assume_role_policy = data.aws_iam_policy_document.codebuild_assume.json
}

data "aws_iam_policy_document" "readonly" {
  statement {
    sid       = "OwnLogs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = [for k, v in aws_cloudwatch_log_group.project : "${v.arn}:*" if local.projects[k].role == "readonly"]
  }
  statement {
    sid       = "PipelineInputArtifacts"
    actions   = ["s3:GetObject", "s3:GetObjectVersion"]
    resources = ["${aws_s3_bucket.artifacts.arn}/*"]
  }
  statement {
    sid       = "PullRunnerImage"
    actions   = ["ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
    resources = [var.runner_repository_arn]
  }
  statement {
    sid       = "EcrAuth"
    actions   = ["ecr:GetAuthorizationToken"]
    resources = ["*"]
  }
  statement {
    sid = "DescribeOnly"
    actions = [
      "eks:DescribeCluster", "eks:ListClusters",
      "ec2:DescribeNatGateways", "ec2:DescribeInstances", "ec2:DescribeVolumes",
    ]
    resources = ["*"]
  }
}

resource "aws_iam_role_policy" "readonly" {
  name   = "${local.p}-readonly"
  role   = aws_iam_role.readonly.id
  policy = data.aws_iam_policy_document.readonly.json
}

# --- CodeBuild projects ------------------------------------------------------

resource "aws_cloudwatch_log_group" "project" {
  for_each          = local.projects
  name              = "/aws/codebuild/${local.p}-${each.key}"
  retention_in_days = var.log_retention_days
}

resource "aws_codebuild_project" "stage" {
  for_each = local.projects

  name          = "${local.p}-${each.key}"
  description   = each.value.desc
  service_role  = each.value.role == "platform" ? aws_iam_role.platform.arn : aws_iam_role.readonly.arn
  build_timeout = each.value.timeout

  artifacts {
    type = "CODEPIPELINE"
  }

  environment {
    compute_type                = each.value.compute
    type                        = "LINUX_CONTAINER"
    image                       = "${var.runner_repository_url}:latest"
    image_pull_credentials_type = "SERVICE_ROLE"

    environment_variable {
      name  = "CLUSTER_NAME"
      value = var.cluster_name
    }
    environment_variable {
      name  = "EKS_PROD_REPO_URL"
      value = var.eks_prod_repo_url
    }
    environment_variable {
      name  = "EKS_PROD_REF"
      value = var.eks_prod_ref
    }
    environment_variable {
      name  = "EKS_LIFECYCLE_REPO"
      value = "/tmp/eks-prod"
    }
    environment_variable {
      name  = "EKS_LIFECYCLE_PARALLELISM"
      value = tostring(var.parallelism)
    }
    environment_variable {
      # Not a secret: lifecycle.yaml's confirmation phrase only guards
      # against a human running `down` by accident.
      name  = "DESTROY_PHRASE"
      value = var.cluster_name
    }
    environment_variable {
      name  = "EXPECTED_BOUND_PVCS"
      value = tostring(var.persistent_volume_count)
    }
    environment_variable {
      name  = "EXPECTED_PERSISTENT_VOLUMES"
      value = tostring(var.persistent_volume_count)
    }
  }

  logs_config {
    cloudwatch_logs {
      group_name = aws_cloudwatch_log_group.project[each.key].name
    }
  }

  source {
    type = "CODEPIPELINE"
    buildspec = yamlencode({
      version = "0.2"
      phases = merge(
        each.value.role == "platform" ? { pre_build = { commands = local.platform_pre_build } } : {},
        { build = { commands = each.value.commands } },
      )
    })
  }

  depends_on = [aws_iam_role_policy.platform_guardrails, aws_iam_role_policy.readonly]
}

# --- Pipelines ---------------------------------------------------------------

data "aws_iam_policy_document" "codepipeline_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["codepipeline.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [var.account_id]
    }
  }
}

resource "aws_iam_role" "codepipeline" {
  name               = "${local.p}-codepipeline"
  assume_role_policy = data.aws_iam_policy_document.codepipeline_assume.json
}

data "aws_iam_policy_document" "codepipeline" {
  statement {
    sid       = "Artifacts"
    actions   = ["s3:GetObject", "s3:GetObjectVersion", "s3:PutObject", "s3:GetBucketVersioning"]
    resources = [aws_s3_bucket.artifacts.arn, "${aws_s3_bucket.artifacts.arn}/*"]
  }
  statement {
    sid       = "RunStages"
    actions   = ["codebuild:StartBuild", "codebuild:BatchGetBuilds", "codebuild:StopBuild"]
    resources = [for p in aws_codebuild_project.stage : p.arn]
  }
  statement {
    sid       = "RunnerImageSource"
    actions   = ["ecr:DescribeImages"]
    resources = [var.runner_repository_arn]
  }
}

resource "aws_iam_role_policy" "codepipeline" {
  name   = "${local.p}-codepipeline"
  role   = aws_iam_role.codepipeline.id
  policy = data.aws_iam_policy_document.codepipeline.json
}

locals {
  pipelines = {
    up   = ["platform-up", "apps-up", "verify-up"]
    down = ["apps-down", "platform-down", "verify-down"]
  }
}

resource "aws_codepipeline" "lifecycle" {
  for_each = local.pipelines

  name           = "${local.p}-${each.key}"
  role_arn       = aws_iam_role.codepipeline.arn
  pipeline_type  = "V2"
  execution_mode = "QUEUED"

  artifact_store {
    location = aws_s3_bucket.artifacts.bucket
    type     = "S3"
  }

  # The runner image is the pipeline's "source". No source-change rule is
  # created for it, so pushing a new image never starts a run.
  stage {
    name = "Source"
    action {
      name             = "RunnerImage"
      category         = "Source"
      owner            = "AWS"
      provider         = "ECR"
      version          = "1"
      output_artifacts = ["runner"]
      configuration = {
        RepositoryName = var.runner_repository_name
        ImageTag       = "latest"
      }
    }
  }

  dynamic "stage" {
    for_each = each.value
    content {
      name = replace(title(replace(stage.value, "-", " ")), " ", "")
      action {
        name            = replace(title(replace(stage.value, "-", " ")), " ", "")
        category        = "Build"
        owner           = "AWS"
        provider        = "CodeBuild"
        version         = "1"
        input_artifacts = ["runner"]
        configuration = {
          ProjectName = aws_codebuild_project.stage[stage.value].name
        }
      }
    }
  }

  depends_on = [aws_iam_role_policy.codepipeline]
}

# --- Schedules (disabled by default) -----------------------------------------

data "aws_iam_policy_document" "events_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["events.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [var.account_id]
    }
  }
}

resource "aws_iam_role" "scheduler" {
  name               = "${local.p}-scheduler"
  assume_role_policy = data.aws_iam_policy_document.events_assume.json
}

data "aws_iam_policy_document" "scheduler" {
  statement {
    actions   = ["codepipeline:StartPipelineExecution"]
    resources = [for p in aws_codepipeline.lifecycle : p.arn]
  }
}

resource "aws_iam_role_policy" "scheduler" {
  name   = "${local.p}-scheduler"
  role   = aws_iam_role.scheduler.id
  policy = data.aws_iam_policy_document.scheduler.json
}

resource "aws_cloudwatch_event_rule" "schedule" {
  for_each = {
    up   = var.up_schedule
    down = var.down_schedule
  }
  name                = "${local.p}-${each.key}-schedule"
  description         = "Starts the ${local.p}-${each.key} pipeline (${each.value})"
  schedule_expression = each.value
  state               = var.schedules_enabled ? "ENABLED" : "DISABLED"
}

resource "aws_cloudwatch_event_target" "schedule" {
  for_each = aws_cloudwatch_event_rule.schedule
  rule     = each.value.name
  arn      = aws_codepipeline.lifecycle[each.key].arn
  role_arn = aws_iam_role.scheduler.arn
}

# --- Failure alerts ----------------------------------------------------------

resource "aws_sns_topic" "alerts" {
  name = "${local.p}-pipeline-alerts"
}

data "aws_iam_policy_document" "alerts" {
  statement {
    sid     = "EventBridgePublish"
    actions = ["sns:Publish"]
    principals {
      type        = "Service"
      identifiers = ["events.amazonaws.com"]
    }
    resources = [aws_sns_topic.alerts.arn]
    condition {
      test     = "ArnEquals"
      variable = "aws:SourceArn"
      values   = [aws_cloudwatch_event_rule.failed.arn]
    }
  }
}

resource "aws_sns_topic_policy" "alerts" {
  arn    = aws_sns_topic.alerts.arn
  policy = data.aws_iam_policy_document.alerts.json
}

resource "aws_cloudwatch_event_rule" "failed" {
  name        = "${local.p}-pipeline-failed"
  description = "A ${local.p} pipeline execution failed or was stopped"
  event_pattern = jsonencode({
    source        = ["aws.codepipeline"]
    "detail-type" = ["CodePipeline Pipeline Execution State Change"]
    detail = {
      pipeline = [for p in aws_codepipeline.lifecycle : p.name]
      state    = ["FAILED", "STOPPED"]
    }
  })
}

resource "aws_cloudwatch_event_target" "failed" {
  rule = aws_cloudwatch_event_rule.failed.name
  arn  = aws_sns_topic.alerts.arn
  input_transformer {
    input_paths = {
      pipeline  = "$.detail.pipeline"
      state     = "$.detail.state"
      execution = "$.detail.execution-id"
    }
    input_template = "\"eks-lifecycle: pipeline <pipeline> <state> (execution <execution>). Both up and down are safe to re-run once the cause is fixed.\""
  }
}

# Optional email subscription. The address is never committed: pass it as
# TF_VAR_alert_email. AWS emails a confirmation link that must be clicked.
resource "aws_sns_topic_subscription" "email" {
  count     = var.alert_email == null ? 0 : 1
  topic_arn = aws_sns_topic.alerts.arn
  protocol  = "email"
  endpoint  = var.alert_email
}
