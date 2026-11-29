# The runner image: ECR repository + a CodeBuild project that builds
# infra/runner/Dockerfile from this (public) repository and pushes it.
#
# Builds are started on demand (`aws codebuild start-build --project-name
# eks-lifecycle-runner-image`), typically after a change merges to main.
# There is deliberately NO webhook: this repository is public, and a
# webhook-triggered build would let pull requests from anyone run code in
# this account with this role.

data "aws_partition" "current" {}

resource "aws_ecr_repository" "runner" {
  name                 = var.name
  image_tag_mutability = "MUTABLE" # `latest` is what the pipelines' source stage tracks; every image is also tagged with its git commit

  image_scanning_configuration {
    scan_on_push = true
  }

  encryption_configuration {
    encryption_type = "AES256"
  }
}

resource "aws_ecr_lifecycle_policy" "runner" {
  repository = aws_ecr_repository.runner.name
  policy = jsonencode({
    rules = [{
      rulePriority = 1
      description  = "Keep the most recent ${var.images_to_keep} images"
      selection    = { tagStatus = "any", countType = "imageCountMoreThan", countNumber = var.images_to_keep }
      action       = { type = "expire" }
    }]
  })
}

resource "aws_cloudwatch_log_group" "build" {
  name              = "/aws/codebuild/${var.name}-image"
  retention_in_days = var.log_retention_days
}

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
  }
}

resource "aws_iam_role" "builder" {
  name               = "${var.name}-image-builder"
  assume_role_policy = data.aws_iam_policy_document.codebuild_assume.json
}

# Least privilege: write its own logs, push to this one repository.
data "aws_iam_policy_document" "builder" {
  statement {
    sid       = "Logs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.build.arn}:*"]
  }
  statement {
    sid       = "EcrAuth"
    actions   = ["ecr:GetAuthorizationToken"]
    resources = ["*"] # account-wide by design; grants nothing by itself
  }
  statement {
    sid = "PushRunnerImage"
    actions = [
      "ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:CompleteLayerUpload",
      "ecr:GetDownloadUrlForLayer", "ecr:InitiateLayerUpload", "ecr:PutImage", "ecr:UploadLayerPart",
    ]
    resources = [aws_ecr_repository.runner.arn]
  }
}

resource "aws_iam_role_policy" "builder" {
  name   = "${var.name}-image-builder"
  role   = aws_iam_role.builder.id
  policy = data.aws_iam_policy_document.builder.json
}

resource "aws_codebuild_project" "image" {
  name          = "${var.name}-image"
  description   = "Builds the eks-lifecycle runner image from ${var.source_repo_url} and pushes it to ECR"
  service_role  = aws_iam_role.builder.arn
  build_timeout = 30

  artifacts {
    type = "NO_ARTIFACTS"
  }

  environment {
    compute_type    = "BUILD_GENERAL1_SMALL"
    image           = "aws/codebuild/amazonlinux-x86_64-standard:5.0"
    type            = "LINUX_CONTAINER"
    privileged_mode = true # required to run docker build

    environment_variable {
      name  = "SOURCE_REPO_URL"
      value = var.source_repo_url
    }
    environment_variable {
      name  = "SOURCE_REF"
      value = var.source_ref
    }
    environment_variable {
      name  = "IMAGE_REPO"
      value = aws_ecr_repository.runner.repository_url
    }
  }

  logs_config {
    cloudwatch_logs {
      group_name = aws_cloudwatch_log_group.build.name
    }
  }

  source {
    type      = "NO_SOURCE"
    buildspec = <<-EOT
      version: 0.2
      phases:
        pre_build:
          commands:
            - git clone --depth 1 --branch "$SOURCE_REF" "$SOURCE_REPO_URL" /tmp/src
            - COMMIT=$(git -C /tmp/src rev-parse --short=12 HEAD); echo "building $SOURCE_REPO_URL@$COMMIT"
            - aws ecr get-login-password --region "$AWS_REGION" | docker login --username AWS --password-stdin "$${IMAGE_REPO%%/*}"
        build:
          commands:
            - docker build --pull -f /tmp/src/infra/runner/Dockerfile -t "$IMAGE_REPO:$COMMIT" -t "$IMAGE_REPO:latest" /tmp/src
        post_build:
          commands:
            - docker push "$IMAGE_REPO:$COMMIT"
            - docker push "$IMAGE_REPO:latest"
    EOT
  }
}
