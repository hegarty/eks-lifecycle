# infra: the eks-lifecycle pipelines

Terragrunt/Terraform for running `eks-lifecycle` unattended in AWS CodePipeline + CodeBuild.

```
eks-lifecycle-up:    Source → BuildRunner → PlatformUp → AppsUp* → VerifyUp
eks-lifecycle-down:  Source → BuildRunner → AppsDown* → PlatformDown → VerifyDown
                                                         * placeholder until the apps exist (GitOps/Flux)
```

| Stage | Runs | Role |
|---|---|---|
| BuildRunner | rebuilds the runner image from this repo's `main` and pushes `:latest`, so every run uses current code and `lifecycle.yaml` | `eks-lifecycle-runner-build` (push to the runner repository only) |
| PlatformUp / PlatformDown | `eks-lifecycle up --yes` / `down --non-interactive` against a fresh clone of `hegarty/eks-prod@main` | `eks-lifecycle-platform` (admin with deny guardrails) |
| AppsUp / AppsDown | `scripts/apps.sh` (placeholder; see the script for what it will do with Flux) | `eks-lifecycle-readonly` |
| VerifyUp | cluster ACTIVE, nodes Ready, every PVC Bound, the 5 persistent volumes re-bound via `ebs-static`, all workloads ready | `eks-lifecycle-readonly` |
| VerifyDown | no cluster, NAT gateways or cluster EC2 left; all 5 persistent volumes present and `available` | `eks-lifecycle-readonly` |

Both pipelines queue executions (never run two at once), and `eks-lifecycle` itself holds a
shared DynamoDB lock, so the up pipeline, the down pipeline and a laptop run can never overlap.
Both directions are safe to re-run after any failure: retry the failed stage in the console.

See [`../SECURITY.md`](../SECURITY.md) for the trust model. In short: no webhooks, no secrets,
nothing runs from a branch or a pull request, and the pipelines cannot change themselves.

## Layout

```
infra/
  root.hcl                       remote state (eks-prod's bucket, key prefix eks-lifecycle/), provider
  runner/Dockerfile              runner image: eks-lifecycle + pinned, checksum-verified tools
  runner/scripts/                verify-up.sh, verify-down.sh, apps.sh (baked into the image)
  live/us-east-1/runner_image/   Terragrunt unit → hegarty/terraform eks_lifecycle/runner_image
  live/us-east-1/pipelines/      Terragrunt unit → hegarty/terraform eks_lifecycle/pipelines
```

The Terraform modules live in the central [`hegarty/terraform`](https://github.com/hegarty/terraform)
repository (`eks_lifecycle/runner_image`: ECR + image build; `eks_lifecycle/pipelines`: roles,
CodeBuild stages, the two pipelines, schedules, alerts), consumed by tag over HTTPS. To change
one: change it there, `make release` a new version, then bump `module_version` in the unit here.
For local iteration, point `$MODULE_SOURCE` at a checkout of that repo.

These units are separate from `hegarty/eks-prod` on purpose: `eks-lifecycle down` never
discovers or destroys them, so the pipelines always outlive the cluster they manage.

## First-time setup (an AWS admin, once)

```bash
cd infra/live/us-east-1
terragrunt run --all apply          # or apply runner_image, then pipelines
aws codebuild start-build --project-name eks-lifecycle-runner-image   # first image (later runs rebuild it themselves)
```

Then give the pipeline roles cluster access. These units live in `hegarty/eks-prod`
(`us-east-1/eks/access_entries/automation` for admin, `automation_readonly` for view) and are
recreated by every `up`.

## Operating

```bash
# Run now
aws codepipeline start-pipeline-execution --name eks-lifecycle-down
aws codepipeline start-pipeline-execution --name eks-lifecycle-up

# The runner image is rebuilt from main by each run's BuildRunner stage - no manual step.
# (For a laptop/one-off rebuild: aws codebuild start-build --project-name eks-lifecycle-runner-image)

# Turn on the daily schedule (times are UTC; see hegarty/terraform eks_lifecycle/pipelines/variables.tf)
#   live/us-east-1/pipelines/terragrunt.hcl: schedules_enabled = true, then apply

# Failure alerts by email (the address is never committed)
TF_VAR_alert_email=you@example.com terragrunt apply   # in live/us-east-1/pipelines, then confirm the email

# A run was killed and left the lock behind (normally it expires after lifecycle.yaml lock.stale_after)
eks-lifecycle unlock --force
```

Logs are in CloudWatch under `/aws/codebuild/eks-lifecycle-*`, 30-day retention.
