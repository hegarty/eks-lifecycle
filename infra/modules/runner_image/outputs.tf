output "repository_name" {
  description = "ECR repository name."
  value       = aws_ecr_repository.runner.name
}

output "repository_arn" {
  description = "ECR repository ARN."
  value       = aws_ecr_repository.runner.arn
}

output "repository_url" {
  description = "ECR repository URL (without tag)."
  value       = aws_ecr_repository.runner.repository_url
}

output "build_project_name" {
  description = "CodeBuild project that builds and pushes the runner image."
  value       = aws_codebuild_project.image.name
}
