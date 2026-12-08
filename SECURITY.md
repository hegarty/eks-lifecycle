# Security

This repository is **public**. It contains the orchestration code and the Terraform for the
pipelines that create and destroy an AWS EKS environment, so it is written on the assumption
that anyone can read every line.

## Reporting a vulnerability

Please **do not open a public issue**. Use GitHub's private vulnerability reporting
(**Security → Report a vulnerability** on this repository).

## What is (and is not) in this repository

- **No secrets, ever.** No AWS keys, tokens, passwords, kubeconfigs, Terraform state, plan
  files or variable files. `.gitignore` excludes them defensively, TruffleHog runs on every
  pull request, and GitHub secret scanning with push protection is enabled.
- **Public identifiers are fine.** The AWS account ID and resource names appear here; they are
  already public in [`hegarty/eks-prod`](https://github.com/hegarty/eks-prod) and grant nothing
  on their own.
- **Personal data stays out.** Alert emails are passed as `TF_VAR_alert_email`, never committed.

## Trust model for the pipelines (`infra/`)

The platform stages run with broad AWS rights (they build and destroy a cluster), so what they
execute must come only from reviewed, protected sources:

| Input | Source | Protection |
|---|---|---|
| Runner image (`eks-lifecycle` binary, tools, scripts, `lifecycle.yaml`) | this repo's `main`, rebuilt by each run's BuildRunner stage | Branch ruleset: PRs, signed commits, required TruffleHog + CI. Every downloaded tool is SHA-256-pinned. |
| Infrastructure definitions | `hegarty/eks-prod` `main` | Same rulesets (managed by `hegarty/github_policy-as-code`). |
| Terraform modules (incl. the pipelines' own: `eks_lifecycle/*`) | `hegarty/terraform` tags, pinned in `infra/live` | Same rulesets; tags created by `make release`. |
| Buildspecs | Inline in `hegarty/terraform` `eks_lifecycle/pipelines`, set by `terraform apply` | Only an AWS admin can change them; the pipelines cannot. |

Hard rules the design relies on:

- **No webhooks.** No CodeBuild project or pipeline is triggered by GitHub. Pull requests,
  including from forks, never run code in the AWS account.
- **Pushing an image never starts a pipeline.** The ECR source has no change-detection rule;
  pipelines start only by an (opt-in) EventBridge schedule or an explicit
  `StartPipelineExecution`.
- **The pipelines cannot modify themselves.** The platform role has an explicit-deny guardrail
  against changing any `eks-lifecycle-*` IAM role or policy, CodeBuild project, pipeline,
  schedule rule, the runner image repository and the artifact bucket. It also cannot create IAM
  users or access keys, cannot create, change or delete identity providers, cannot touch
  Organizations or SSO, and cannot delete the persistent EBS volumes, RDS, buckets, tables,
  secrets or KMS keys, or objects in the retained data buckets. It also cannot act outside its
  region. These denies are the backstop if `lifecycle.yaml` ever fails to retain something.
- **Least privilege elsewhere.** The apps and verify stages use a read-only role with an explicit
  minimal policy (not `ReadOnlyAccess`, which can read Terraform state and the secrets in it);
  in the cluster it has `AmazonEKSViewPolicy` plus get/list/watch on Flux's kinds only
  (`eks-prod` `eks/rbac/flux_view`), never Secrets. Both
  image builders (`eks-lifecycle-runner-image`, and each run's BuildRunner stage) can only push
  to the runner repository, and only ever build this repo's `main`.
- **No credentials to leak from builds.** GitHub repositories are public and cloned over HTTPS
  without a token; AWS credentials are the CodeBuild roles' own short-lived ones.

If you change `infra/`, keep every one of these properties. If you need to break one, write it
down in `ADR.md` first.
