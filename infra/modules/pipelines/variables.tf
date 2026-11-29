variable "account_id" {
  description = "AWS account ID."
  type        = string
}

variable "aws_region" {
  description = "Region the pipelines (and the cluster) live in; the platform role is denied all other regions."
  type        = string
}

variable "name_prefix" {
  description = "Prefix for every resource. The platform role's self-protection guardrails match on it."
  type        = string
  default     = "eks-lifecycle"
}

variable "runner_repository_name" {
  description = "ECR repository holding the runner image (the pipelines' source)."
  type        = string
}

variable "runner_repository_arn" {
  description = "ARN of the runner ECR repository."
  type        = string
}

variable "runner_repository_url" {
  description = "URL of the runner ECR repository (no tag)."
  type        = string
}

variable "cluster_name" {
  description = "EKS cluster managed by the pipelines (also the down confirmation phrase)."
  type        = string
  default     = "eks-prod"
}

variable "eks_prod_repo_url" {
  description = "Public HTTPS URL of the Terragrunt repository eks-lifecycle operates on."
  type        = string
  default     = "https://github.com/hegarty/eks-prod.git"
}

variable "eks_prod_ref" {
  description = "Branch or tag of eks_prod_repo_url to run. Only protected refs belong here - it is applied with platform-admin rights."
  type        = string
  default     = "main"
}

variable "parallelism" {
  description = "eks-lifecycle --parallelism."
  type        = number
  default     = 8
}

variable "persistent_volume_count" {
  description = "Number of retained EBS data volumes the verify stages expect."
  type        = number
  default     = 5
}

variable "platform_timeout_minutes" {
  description = "CodeBuild timeout for the platform stages. Must stay below eks-lifecycle's lock.stale_after (3h)."
  type        = number
  default     = 120

  validation {
    condition     = var.platform_timeout_minutes <= 150
    error_message = "Keep the platform timeout well under lifecycle.yaml lock.stale_after (3h), or a killed run's lock could be taken over while its Terraform is still running."
  }
}

variable "schedules_enabled" {
  description = "Enable the up/down EventBridge schedules. Off by default: turning the schedule on is a deliberate decision."
  type        = bool
  default     = false
}

variable "up_schedule" {
  description = "EventBridge schedule for the up pipeline (UTC). Default: weekdays 11:00 UTC (06:00 US Eastern standard time)."
  type        = string
  default     = "cron(0 11 ? * MON-FRI *)"
}

variable "down_schedule" {
  description = "EventBridge schedule for the down pipeline (UTC). Default: weekdays 00:00 UTC (19:00 US Eastern standard time)."
  type        = string
  default     = "cron(0 0 ? * TUE-SAT *)"
}

variable "alert_email" {
  description = "Optional email for failure alerts. Never commit it - set TF_VAR_alert_email."
  type        = string
  default     = null
  sensitive   = true
}

variable "log_retention_days" {
  description = "CloudWatch retention for CodeBuild logs."
  type        = number
  default     = 30
}
