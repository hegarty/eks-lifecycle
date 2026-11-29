variable "account_id" {
  description = "AWS account ID (used in the CodeBuild trust policy's aws:SourceAccount condition)."
  type        = string
}

variable "name" {
  description = "Base name for the ECR repository and the image build project."
  type        = string
  default     = "eks-lifecycle-runner"
}

variable "source_repo_url" {
  description = "Public HTTPS URL of the repository containing infra/runner/Dockerfile."
  type        = string
  default     = "https://github.com/hegarty/eks-lifecycle.git"
}

variable "source_ref" {
  description = "Branch or tag to build from. Only protected refs belong here - the image runs with platform-admin rights."
  type        = string
  default     = "main"
}

variable "images_to_keep" {
  description = "How many images the ECR lifecycle policy keeps."
  type        = number
  default     = 10
}

variable "log_retention_days" {
  description = "CloudWatch retention for build logs."
  type        = number
  default     = 30
}
