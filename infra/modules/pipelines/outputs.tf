output "pipeline_names" {
  description = "CodePipeline names, keyed by direction (up/down)."
  value       = { for k, p in aws_codepipeline.lifecycle : k => p.name }
}

output "platform_role_arn" {
  description = "Role the platform stages run as (needs an EKS access entry: eks-prod access_entries/automation)."
  value       = aws_iam_role.platform.arn
}

output "readonly_role_arn" {
  description = "Role the apps/verify stages run as (EKS view access: eks-prod access_entries/automation_readonly)."
  value       = aws_iam_role.readonly.arn
}

output "alerts_topic_arn" {
  description = "SNS topic receiving pipeline failure alerts."
  value       = aws_sns_topic.alerts.arn
}
