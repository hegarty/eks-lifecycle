# eks-lifecycle

A small Go CLI that tears down and rebuilds the [`eks-prod`](https://github.com/hegarty/eks-prod)
EKS platform — cluster, nodes, NAT gateways, add-ons — in parallel and unattended, while the
stateful workloads' EBS data survives every cycle. It runs from a laptop or from the AWS
CodePipelines defined in [`infra/`](infra/README.md).

- **`eks-lifecycle down`**: destroys everything disposable; keeps the VPC, RDS, S3, ECR,
  secrets, log groups and the persistent EBS data volumes.
- **`eks-lifecycle up`**: rebuilds it all and re-attaches every stateful workload to its
  original data.
- **Applications are not deployed by this tool.** They are GitOps-managed (Flux, being wired
  in), reconciled by the cluster itself after every `up`.

See [`ADR.md`](ADR.md) for the design rationale, [`SECURITY.md`](SECURITY.md) for the security
model of this public repository and its pipelines, and [`SESSION.md`](SESSION.md) for current
status.

This repo is intentionally separate from `eks-prod`: it operates *on* that repo rather than
living inside it, the same way `github_policy-as-code` operates on GitHub repos it doesn't
contain. That separation is also what keeps the pipelines from ever destroying themselves.

## Required tools

Validated against, on this machine:

| Tool | Version seen |
|---|---|
| terragrunt | 0.77.22 |
| terraform | 1.11.4 |
| kubectl | v1.32.2 (client) |
| helm | v3.18.5 |
| aws CLI | 2.27.2 |
| go | 1.25.14 (pinned in `.tool-versions`) |

Run `eks-lifecycle doctor` to check these (and much more) against whatever's actually
installed — don't trust this table over its output.

## Build

```bash
make build        # -> ./eks-lifecycle
make test          # internal/* unit tests, all against a fake command runner — never touches AWS
make ci            # fmt-check, vet, build, test
```

## Configuration — `lifecycle.yaml`

See the committed [`lifecycle.yaml`](lifecycle.yaml) for the real, annotated manifest this
tool uses against `eks-prod` — every `overrides`/`manifests` entry in it exists because
Terragrunt's own `dependency` blocks can't express it (explained inline and in ADR.md).
Key sections:

- `infra.repo_path` — the `eks-prod` checkout (override with `--repo` or `$EKS_LIFECYCLE_REPO`).
- `infra.aws` — expected account/region; `doctor`/`up`/`down` refuse to proceed against a
  mismatched profile.
- `infra.overrides` — per-unit `tier` (`foundation`/`disposable`), `retain`, and
  `extra_depends_on` for hidden ordering Terragrunt's graph doesn't see.
- `infra.manifests` — the one non-Terragrunt, kubectl-applied step (Karpenter's
  NodePool/EC2NodeClass).
- `lock` — `backend: dynamodb` (shared by laptop and pipeline runs, in the Terraform lock
  table) or `file` (one machine); `stale_after` must exceed the longest possible run.
- `infra.persistent_volumes_unit` / `persistent_volume_selector` — the static-PV unit whose
  PVCs are released before it's torn down (see ADR.md).
- `applications` — empty on purpose: apps are deployed by GitOps (Flux), not by this tool
  (ADR.md, "application deployment moves out"). The engine still supports app steps until
  Flux lands.

## Commands

```
eks-lifecycle doctor  [--repo DIR] [--config FILE] [--profile NAME] [--skip-network]
eks-lifecycle graph   [--repo DIR] [--config FILE] [--down] [--format text|dot|json]
eks-lifecycle plan    up|down [--out DIR] [--include-retained]
eks-lifecycle up      [--plan DIR] [--yes] [--dry-run] [--only UNIT] [--parallelism N]
eks-lifecycle down    [--plan DIR] [--include-retained] [--dry-run] [--parallelism N]
                      [--non-interactive --confirm PHRASE]
eks-lifecycle status  [--repo DIR] [--config FILE]
eks-lifecycle resume  [--yes] [--non-interactive --confirm PHRASE] [--parallelism N]
```

`--parallelism N` (default 8, or `$EKS_LIFECYCLE_PARALLELISM`) bounds how many steps run at
once. Steps with no dependency path between them run concurrently; `--parallelism 1` is the
old strictly-sequential behaviour, in exactly `graph` order. Concurrent steps' Terragrunt
output is line-prefixed with the unit (`[eks/cluster] ...`).

`doctor`/`graph`/`status`/`plan` never change anything. `up`/`down` are the only commands
that mutate infrastructure, and only by applying a saved plan — either one generated inline
immediately before applying (the default, no `--plan` flag), or one saved earlier by
`plan up`/`plan down` and reviewed by a human in between (`--plan DIR`). Applying a saved
plan verifies the repo is still at the exact commit the plan was generated against; if it
isn't, `up`/`down` refuse and ask you to re-run `plan`.

### Examples

```bash
# What would `up` do, in what order, right now?
./eks-lifecycle graph

# Full preflight: tools, AWS identity/account/region, state backend, placeholder ARNs,
# module tags (or $MODULE_SOURCE), lifecycle.yaml validity, lock state.
./eks-lifecycle doctor

# Review a teardown before running it for real.
./eks-lifecycle plan down --out /tmp/eks-prod-down-$(date +%s)
./eks-lifecycle down --plan /tmp/eks-prod-down-1234567890

# Bring everything up, reviewing the plan inline before it applies.
./eks-lifecycle up

# Default teardown (Mode 2 — see ADR.md): destroys disposable cluster resources,
# retains RDS/S3/Secrets/ECR/budgets/VPC.
./eks-lifecycle down

# Full teardown including retained foundations (RDS/S3/VPC/ECR/budgets; Secrets Manager
# secrets are never destroyed by this tool, even here) — only
# after any Terraform-side safeguards (e.g. RDS deletion_protection) are disabled by hand.
./eks-lifecycle down --include-retained

# Reconcile real state and continue an interrupted run.
./eks-lifecycle resume

# Future-automation path: no interactive prompt at all.
./eks-lifecycle down --non-interactive --confirm eks-prod
```

## Daily teardown and rebuild (what's ephemeral, what persists)

`down` then `up` is a routine, fully unattended cycle — validated end to end against the
live `eks-prod` account (see `SESSION.md` for the run log and timings).

| Destroyed by `down`, recreated by `up` | Kept across the cycle |
|---|---|
| EKS cluster, system node group, every Karpenter node | **EBS data volumes** (`eks/persistent/ebs_volumes`) — Redpanda, Loki, Tempo, Prometheus, Grafana |
| NAT gateway + EIP, IGW, route tables | VPC + subnets, RDS, S3 raw archive, ECR, Secrets Manager secrets, budgets |
| Cluster/node IAM roles, security groups, access entries, Pod Identity associations | CloudWatch log groups (containers, events) — logs stay queryable after teardown |
| Every Helm release / Kubernetes object | `AWSServiceRoleForEC2Spot`, Grafana admin credentials (Secrets Manager) |

How the data survives: the EBS volumes are owned by a retained Terraform unit (with
`prevent_destroy`), not by the cluster. On `up`, `eks/storage/static_pvs` creates
PersistentVolumes pointing at those volume IDs, pre-bound to the exact PVC names the charts
create — so each workload re-attaches to its existing data instead of provisioning an empty
volume. Anything previously created by hand in the cluster (e.g. the Grafana admin Secret)
now lives in Secrets Manager and is re-materialised by `eks/addons/observability_namespace`.

Unattended form (what a scheduler runs):

```bash
eks-lifecycle down --non-interactive --confirm eks-prod
eks-lifecycle up --yes
```

From a laptop with an SSO profile, export the role credentials once first, so the ~8
concurrent Terraform processes don't each refresh SSO credentials (two such refreshes
failed with `GetRoleCredentials ... StatusCode: 0` in testing):

```bash
eval "$(aws configure export-credentials --profile tsh-eks-prod --format env)"
unset AWS_PROFILE; export AWS_REGION=us-east-1
```

Both commands are **safe to re-run** after an interruption (Ctrl-C, a failed step, a
laptop sleep): `down` skips units whose state is already empty and tolerates
already-removed CRDs; `up` re-plans every unit and only applies real changes. On macOS,
`up`/`down`/`resume` keep the machine awake for their duration (`caffeinate`), but not with
the lid closed on battery.

### Running it from CodeBuild later (not done yet — the gaps to close)

The engine already has no TTY dependency (`--yes`, `--non-interactive --confirm`), no laptop
paths (`$EKS_LIFECYCLE_REPO`, `$EKS_LIFECYCLE_CONFIG`, `$EKS_LIFECYCLE_PARALLELISM`), works
without `$MODULE_SOURCE` (every referenced `hegarty/terraform` tag exists and matches what's
deployed), and works with an empty `--profile` (default credential chain = the CodeBuild
role). Still needed:

1. **Cluster access for the CodeBuild role** — add its ARN to
   `us-east-1/eks/access_entries/users` (today only the org-admin SSO role is cluster admin).
   Without it every Kubernetes-API step after `eks/cluster` fails Unauthorized.
2. **A shared lock** — `internal/lock` is a local file (one machine). Two scheduled runs, or
   a scheduled run plus a laptop run, need an S3-conditional-write or DynamoDB lock.
3. **Build image tools** — `terragrunt`, `terraform`, `kubectl`, `helm`, `aws`, plus `yq`
   (Redpanda's `fix-probes.sh` postrender) and `git` (SSH access to `hegarty/terraform`).
4. **History** — `--json-logs` output to CloudWatch is enough; the local history file is
   per-run in CodeBuild (it was always non-authoritative).

## Required configuration before a first-ever `up`

`doctor` checks all of these. One-time account setup (done for `eks-prod`): the Terraform
state S3 bucket + DynamoDB lock table, an AWS identity in account `868150784168`, and the real
admin principal in `us-east-1/eks/access_entries/users`. `$MODULE_SOURCE` is optional — every
module this repo references is tagged in `hegarty/terraform`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | generic failure |
| 2 | interrupted (SIGINT/SIGTERM) |
| 3 | another lifecycle operation is already running (lock held) |
| 4 | usage error |
| 5 | confirmation declined or required (teardown) |
| 6 | `doctor` found a blocking issue |
| 7 | `doctor` found only warnings |

## Safety notes

- **Never force-unlocks.** A held Terraform/Terragrunt backend lock is left alone; this
  tool's own local lock (same-machine only — see ADR.md) reclaims a lock only when the
  recorded PID is no longer running, never a live one.
- **Never auto-rolls-back.** A failed `up` stops exactly where it is; nothing already
  applied is destroyed to "clean up."
- **Never flips a Terraform-side safeguard itself** (e.g. RDS's `deletion_protection`) —
  that's always a deliberate, separate, human action.
- **Local execution history is a hint, not proof.** `status`/`resume` always re-derive real
  state (Terraform state-object existence via S3, live cluster/node checks) rather than
  trusting the local history file.

## Testing

Every `internal/*` package is tested against a fake command `Runner` — no test in this repo
ever shells out to a real `terragrunt`/`aws`/`kubectl`/`helm` binary, so `go test ./...` is
safe to run with no AWS credentials at all. See `ADR.md` for what each package's tests cover.
