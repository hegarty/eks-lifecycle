# ADR: eks-lifecycle — orchestrating eks-prod's infrastructure and application lifecycle

## Status

**Accepted** (2026-10-11), with dated updates since (latest 2026-12-14: ephemeral edge,
teardown bounds, provider mirror). The repo-location decision (separate repo vs. living inside
`eks-prod`) was revisited mid-review and changed from the original brief's assumption; that
change is captured below, not hidden.

## Problem and goals

`eks-prod` is a brand-new, Terragrunt-managed, shared EKS cluster — at the time this was
written, **never applied**: no AWS resources, no remote state, 35 Terragrunt units plus one
kubectl-applied manifest step. Its owner wants to bring it up when needed and tear the
expensive parts back down to save money, by hand from a laptop today, with the same logic
usable from a scheduled runner later. Goals, in order:

1. Make the Terragrunt repo itself the source of truth for what exists and in what order —
   never a second, hand-maintained model of it.
2. Make "down" save real money without risking the data/config this platform can't
   regenerate (RDS, S3 raw archive, Secrets Manager, ECR images).
3. Make failures legible and recoverable, never silently papered over by an automatic
   rollback or a blind retry.
4. Don't block any of the above on application deploy tooling that doesn't exist yet.
5. Don't design anything that would need rewriting to run from Lambda/Step Functions later,
   without actually building that now.

## Repository findings

Full detail lived in the implementation plan; the load-bearing ones:

- **Nothing has ever been applied.** No state bucket, no lock table, no AWS resources.
- **`us-east-1/eks/access_entries/users`'s `principal_arn` is still a placeholder**
  (`REPLACE_ME_ADMIN_ROLE`) — blocking for a real `up`.
- **No AWS profile for account `868150784168` exists yet.** Per the user, the tool runs
  under org-admin access (the IAM Identity Center "Admin" job function permission set) in
  that account, matching how their existing `tsh-*` profiles are set up elsewhere; this
  tool does not fabricate the account-specific SSO role ARN needed for (2) above.
- **Module versioning has two real, mutually exclusive modes**: `$MODULE_SOURCE` set
  (resolves every `terraform { source = ... }` to a local `hegarty/terraform` checkout,
  `?ref=` ignored — the normal local-iteration mode per that repo's own
  `docs/terraform-versioning.md`, and how this machine is actually configured) or unset
  (resolves to a tagged git ref). **Almost none of the git tags `eks-prod` needs exist yet**
  (`eks/cluster`, `iam`, `eks/node_group` are tagged; the other ~15 module paths this repo
  references are not). `doctor` detects and reports whichever mode is active.
- **Terragrunt 0.77.22 exposes its own dependency graph, fully offline**:
  `terragrunt find --dag --json --dependencies` needs no AWS credentials and no module
  source resolution at all. This is the actual source of truth this tool shells out to —
  not a hand-rolled HCL parser.
- **A real hidden ordering gap**, confirmed against `hegarty/terraform`'s module code: every
  `eks/addons/helm`-based release sets `wait = true, atomic = true`, so applying it blocks
  until pods are Ready — but no addon has a `dependency` block on `eks/system_node_group`
  (the only node a Helm release can actually schedule onto before Karpenter itself exists).
  `eks-prod/docs/deployment.md`'s runbook notes this in prose; Terragrunt's own graph
  cannot see it. Declared as `extra_depends_on` in `lifecycle.yaml`.
- **No `dependency` block anywhere sets `mock_outputs`.** Strictly sequential, one-unit-at-
  a-time apply, in topological order, isn't a style preference here — it's required, or a
  downstream unit's plan/apply hard-fails resolving an unapplied dependency's outputs.
- **Retention safeguards already exist, Terraform-side, for the resources that matter
  most**: RDS has `deletion_protection = true` (blocks destroy until a human disables it)
  and `skip_final_snapshot = false` (always snapshots first); S3's raw archive has
  `force_destroy = false`. There are **no `lifecycle { prevent_destroy }` blocks** anywhere
  in the referenced modules — this tool's own retention tier is the only *additional*
  safeguard that exists today.
- **RDS lives inside the shared VPC**, so the VPC cannot be torn down independently of RDS —
  it must be retained alongside the `workloads/commerce-intel/*` foundations, not treated as
  part of the disposable cluster layer.
- **Application deploy mechanisms genuinely don't exist yet.** `shop_ingestor`,
  `shop_analytics`, `shop_notifier` (found via `shop_docs`, not a disk scan) each have a
  `Dockerfile` and a `Makefile` with `build/test/vet/lint/fmt/docker` targets — no Helm
  chart, no Kubernetes manifests, no deploy target. Confirmed by both their own directory
  listings and `shop_docs/SESSION.md`. This is a known, explicitly-deferred gap in that
  project, not something to be worked around here.
- **No EKS Pod Identity Agent or EBS CSI driver addon exists anywhere in this Terragrunt
  tree**, despite `eks/karpenter`/`eks/pod_identity` creating Pod Identity associations and
  `eks/storage_class` provisioning an `ebs.csi.aws.com` StorageClass. This is a gap in
  `eks-prod`/`hegarty/terraform` itself, out of scope for this tool to fix, but worth
  `status`/`doctor` surfacing once a cluster exists to check against.

## Repo location (revisited decision)

The original brief assumed this tool would live inside `eks-prod`. Mid-review, the user
asked to move it to its own repo instead, matching their existing convention
(`github_policy-as-code`, `terragrunt-runner` operate on infrastructure/config they don't
contain). **Decision: `eks-lifecycle` is its own repo**, referencing `eks-prod`'s path as
configuration (`lifecycle.yaml`'s `infra.repo_path`, overridable via `--repo` /
`$EKS_LIFECYCLE_REPO`) rather than assuming co-location. `eks-prod` itself is untouched
beyond a one-line pointer in its `README.md`.

## Dependency ordering

The dependency graph is Terragrunt's own (`terragrunt find --dag --json --dependencies`),
parsed into `internal/tgraph`, merged with:

- **Tier/retention overrides** (`infra.overrides` in `lifecycle.yaml`) — which units are
  `foundation` (retained by default) vs. `disposable`.
- **Extra dependency edges** for the Helm-addon-needs-a-node gap above.
- **One manifest node** (`manifest:karpenter-crds`) for the kubectl-applied
  NodePool/EC2NodeClass step, depending on both the Karpenter Helm release and its access
  entry.
- **Application nodes**, depending on whichever infra units and other applications
  `lifecycle.yaml` declares.

`internal/tgraph` runs its own deterministic topological sort (Kahn's algorithm, lexical
tie-break) and cycle detection — it does not simply trust Terragrunt's own ordering, even
though in practice they agree; this is what lets dependency sorting, cycle detection, and
reverse-order correctness be unit-tested with handcrafted fixtures instead of only
exercised against the real 35-unit graph.

`down` order is exactly the reverse of `up` order, filtered to exclude any node whose tier
is `foundation` or whose `retain` is true, unless `--include-retained` is passed. Because
it's a strict reversal of one real graph rather than a second hand-maintained list, a
dependent is always destroyed before its dependency even when `--include-retained` pulls
foundations back into scope (verified by `TestDown_IncludeRetained_StillDestroysDependentsFirst`).

### Update, 2026-11-28: parallel execution

`up`/`down`/`resume` now execute the graph as a DAG rather than a list
(`internal/orchestrator/dag.go`): a step starts as soon as everything it waits on has
finished (for `down`, the reverse graph — a node is torn down once everything depending on
it is gone), with at most `--parallelism` (default 8) in flight. Semantics are otherwise
unchanged: post-step readiness hooks gate dependents; after the first failure no new step
starts but in-flight steps finish (never kill an apply mid-way), and nothing is rolled
back; `--parallelism 1` reproduces the sequential order exactly (unit-tested, as are real
concurrency, dependents-wait, reverse-graph teardown and failure behaviour, under `-race`).

What parallelism forced into the open:

- **Every ordering requirement must be an explicit edge.** The sequential runner had been
  satisfying several only by lexical luck. `lifecycle.yaml` now carries them, each with its
  reason: node group after NAT/routes and access entries; Kubernetes-API units after the
  admin access entry; every addon after Cilium (it taints new nodes until ready); Karpenter
  and the OTel collectors after the Pod Identity agent; stateful addons after the EBS CSI
  driver, static PVs and the Karpenter NodePool. Reversed, the same edges are teardown
  safety — e.g. Karpenter keeps networking, credentials and NAT egress until its NodePool is
  deleted and its instances are confirmed terminated, so a parallel `down` cannot orphan EC2.
- **`terragrunt find --dependencies` ignores `dependencies { paths = [...] }` blocks**
  (0.77.22) — they were invisible to this tool. `terragrunt.Discover` now reads them from
  each unit's `terragrunt.hcl` and merges them in.
- **Concurrent Terragrunt runs race on shared dependency caches** ("Required plugins are not
  installed", "unexpected end of JSON input"). Every plan/apply now sets
  `TG_DEPENDENCY_FETCH_OUTPUT_FROM_STATE=true` (dependency outputs read straight from S3
  state — no init in the dependency's directory) plus non-interactive flags.

Measured on the first real cycle (2026-11-28, `--parallelism 8`): parallel destroy-planning
of all 40 steps took 89s; the full `down` took ~15 min, dominated by AWS itself (managed
node group deletion 8.6 min, cluster deletion 3.8 min) — the critical path, not the step
count, is now what bounds the cycle.

The first `up` and the second `down` then surfaced three more problems, all fixed and since
validated live by a clean `down` (40/40) + `up` (53/53, 0 retries) on 2026-11-29: a pod-IP
admission webhook (cert-manager)
unreachable from the EKS control plane under Cilium overlay networking → `hostNetwork`; a
provisioning StorageClass on pre-bound static PVs letting the scheduler pick the wrong AZ →
a `kubernetes.io/no-provisioner` class; and PV teardown hanging on `pv-protection` because
StatefulSet PVCs outlive `helm uninstall` → a `PreDeleteHooks` step
(`infra.persistent_volumes_unit` / `persistent_volume_selector`) deletes those PVCs first.
Also: a laptop that sleeps mid-run suspends Terraform with expiring credentials — the
second `down` failed that way — so `up`/`down`/`resume` now hold a macOS `caffeinate`
assertion for their lifetime. CodeBuild has no such problem.

**`down` must be re-runnable from any partial state** — finishing that interrupted teardown
needed three more changes: (1) a unit whose dependencies are already destroyed can't even be
parsed by Terragrunt, so destroy-planning first reads the unit's own S3 state and treats zero
managed resources as "already gone"; (2) `kubectl delete -f` on objects whose CRDs are gone
fails despite `--ignore-not-found`, so a missing resource *type* counts as deleted (only when
every error line is of that kind); (3) credential/network blips (`GetRoleCredentials ...
StatusCode: 0`, from ~8 concurrent processes each refreshing SSO credentials) are retried as
transient — the classifier now reads a failed command's full output, not just `err.Error()`
(the first stderr line) — and planning is retried like apply. With SSO, export role
credentials once (`aws configure export-credentials --format env`) rather than letting each
process refresh them.

## Up/down semantics and retained resources

Three possible meanings of "down" were evaluated, per the task's cost model
(`shop_docs/docs/cost-model.md`, cited rather than re-derived):

| Mode | What it destroys | What it retains | Monthly cost eliminated |
|---|---|---|---|
| 1. Scale to zero | Node group desired size only | Everything, including the cluster | Only node compute (~$10-25/mo) — still pays EKS control plane (~$73), NAT (~$33+), NLB (~$16-18) |
| **2. Disposable teardown (default)** | All of `eks/*`, `networking/{nat,internet_gateway,routes/*}` | `networking/vpc`, all of `workloads/commerce-intel/*`, budgets | Control plane + NAT + NLB + node costs — the large majority of run-rate |
| 3. Full teardown | Everything, including retained foundations, except Secrets Manager secrets (never destroyed, 2026-12-29) | Secrets Manager secrets | Everything — but RDS/S3/ECR data is gone (RDS blocked by `deletion_protection` until a human disables it) |

**Decision: Mode 2 is the default `down`.** It balances cost savings (eliminates the
dominant fixed costs) against restoration time (`up` from this state re-creates the EKS
control plane and reinstalls addons — dominated by `aws_eks_cluster` reaching ACTIVE,
roughly 15-25 minutes) and data preservation (RDS/S3/Secrets/ECR never touched). Mode 1 is
available as `down --mode=scale` were it ever needed, but isn't built in this first
iteration — it saves the least and wasn't asked for. Mode 3 requires `--include-retained`
plus whatever Terraform-side safeguards (RDS `deletion_protection`) a human has separately
disabled; this tool never disables them itself.

Retained by default, and why: `networking/vpc` (RDS lives in its subnets),
`workloads/commerce-intel/rds` (`deletion_protection=true`), `.../s3/raw_archive`
(`force_destroy=false`, the durable replay source), `.../secrets/*` (out-of-band
credentials, not reproducible by re-applying Terraform), `.../ecr/*` (pushed images, same
reason), `.../budgets` (no reason to ever couple this to cluster lifecycle).

**Update, 2026-11-28**: added `us-east-1/account/service_linked_roles` to the retained set.
It creates account-wide IAM service-linked roles (today `AWSServiceRoleForEC2Spot`, which
Karpenter's spot launches require), and those exist once per AWS account, not per cluster.
Worth recording as a general rule, because it was caught only by checking: discovery picks
up every Terragrunt unit automatically, and a unit with no `overrides` entry defaults to
`tier: disposable`. So a newly added account-scoped unit is **destroyed by the next default
`down`** unless it gets a `foundation`/`retain` override in `lifecycle.yaml` at the same
time. Check with `eks-lifecycle graph --down`: a retained unit is absent from the default
output and appears only with `--include-retained`.

**Update, 2026-11-28 (later): the Redpanda/PVC data-durability gap is closed — for every
stateful workload, not just Redpanda.** The 2026-11-27 note below chose "decouple the EBS
volume's lifecycle from the Helm-managed StatefulSet/PVC; `Retain` + a static PV re-bound on
each `up`". Implemented that way, for all five PVC-backed workloads (Redpanda, Loki, Tempo,
Prometheus, Grafana):

- `eks-prod/us-east-1/eks/persistent/ebs_volumes` (module `ebs/persistent_volumes`) owns the
  volumes — the five CSI-provisioned originals were *imported*, not recreated, so no data
  moved. Retained on `down`, and the module hard-codes `prevent_destroy`, so even
  `--include-retained` fails instead of deleting data.
- `eks-prod/us-east-1/eks/storage/static_pvs` (module `eks/static_persistent_volumes`)
  creates, in each new cluster, PersistentVolumes for those volume IDs pre-bound via
  `claimRef` to the exact PVC names the charts create; reclaim policy `Retain`. The PVCs bind
  to them instead of dynamically provisioning empty volumes.
- Hand-created cluster state was the other rebuild blocker: `grafana-admin-credentials` now
  lives in Secrets Manager (`eks-prod/grafana-admin`, retained) and is re-created by
  `eks-prod/us-east-1/eks/addons/observability_namespace` on every `up`.

Also retained now: `eks/persistent/{ebs_volumes,grafana_admin_secret}` and
`eks/logging/cloudwatch_log_groups` (CloudWatch is the copy of the cluster's logs that must
outlive it). Before first use, all five volumes were snapshotted (tag
`purpose=eks-lifecycle-pre-automation-safety`) — safe to delete once a few cycles have run.

**Update, 2026-11-27**: Mode 2 reconfirmed directly with the user as the right default,
including an explicit preference for eliminating the EKS control plane and NAT Gateway cost
entirely (not just scaling compute to zero) — matching what this ADR already concluded Mode
1 would under-deliver on. One real gap this original analysis couldn't have caught: Redpanda
(`addons/redpanda`) was added to the architecture after this ADR was written, and its PVC
is not on the retained list above. With the `gp3` StorageClass's `reclaimPolicy: Delete`, a
Mode 2 teardown destroys Redpanda's data volume along with the cluster, every cycle — a real
problem once real topic data exists, not covered by anything decided here. Chosen direction,
not yet designed or implemented: decouple the actual EBS volume's lifecycle from the
Helm-managed StatefulSet/PVC entirely (`reclaimPolicy: Retain` + a statically-defined
`PersistentVolume` referencing the known, persistent volume ID, re-bound as part of each
`up`) rather than a snapshot-restore approach — a continuously-alive volume is cheap (a few
cents/GB-month idle) and avoids the cold-start/resync cost a snapshot restore would impose
each morning, which matters given the goal is a *faster* rebuild, not only a cheaper one.
See `eks-prod/SESSION.md` for the live infrastructure context this was found against.

**Update, 2026-12-12/14: the DevMoto edge, retained identity, and what follows the cluster.**
DevMoto identity (shop_docs ADR-0019) added units that must survive `down` and are
retained: the ACM certificate, SES identity, ECR repositories, GitHub OIDC roles and
Secrets Manager shells. The VPC's internet gateway and public route are retained too (free;
first needed while the ALB was retained). The public ALB + WAF were first retained, then
made **disposable** at the owner's request (no idle ALB cost): `workloads/identity/edge` is
created on `up` and destroyed on `down`, and `workloads/identity/dns` points the four
DevMoto hostnames at whichever ALB exists. Those records live in the **management
account's** zone; the unit writes them through a role there that Route 53's
`ChangeResourceRecordSets` condition keys limit to exactly those four names (A/AAAA). The
platform role's reach into the management account is therefore four hostnames. Flux
depends on `identity/dns`, so on `up` the target groups and hostnames exist before the
apps' TargetGroupBindings; on `down` the apps go first.

## Application deployment ownership

No GitOps controller (Argo CD/Flux) exists in this repo today — Terragrunt/Helm is the only
deployment mechanism established, so this tool is the deploy owner, not a second one
competing with an existing reconciler. If that changes, the right move is for `up`/`down`'s
application phase to hand off to that reconciler's readiness model instead of extending this
tool's own deploy path.

`shop_ingestor`/`shop_analytics`/`shop_notifier` are declared in `lifecycle.yaml` with real
repo paths and real infra dependencies (their Pod Identity units, Cilium, the Karpenter
manifest step) but `status: not_ready` and no `deploy`/`readiness`/`teardown` commands,
because none currently exist. `up` skips a non-deployable app with a warning, not a failure
— this is the correct, current state of the platform, not a gap in this tool.
`example-echo-app` is a clearly-fake manifest entry (harmless `echo` commands) that exercises
the full deploy/readiness/teardown mechanism end-to-end in both manual runs and tests.

### Update, 2026-11-29: application deployment moves out — superseded

**Decision: this tool owns the platform only; applications are deployed by GitOps (Flux).**
The original reasoning ("no reconciler exists, so this tool is the deploy owner") no longer
fits where the platform is going:

- **Different cadence.** The platform cycles on a schedule (daily `down`/`up`); apps deploy on
  every merge. Routing app releases through the tool that can destroy the cluster couples the
  two for no benefit.
- **Different blast radius.** The platform runner holds near-admin credentials; an app pipeline
  should only push an image and change Git.
- **The daily rebuild needs self-healing apps.** A reconciler in the cluster re-syncs the apps
  from Git after every `up`, however the cluster was rebuilt (pipeline or laptop).

So: `up` will install Flux as a platform add-on, and `eks-lifecycle` ends at "platform ready".
`lifecycle.yaml`'s `applications:` list is now empty. The engine's app-step support stays for
now (unused) and can be removed once Flux lands. Per-app *AWS* resources (Pod Identity roles,
RDS, S3, ECR, secrets) stay in `eks-prod`.

**Automation: two CodePipelines, deployed from this repository's `infra/`** (Terragrunt units; the modules are `eks_lifecycle/*` in the central `hegarty/terraform` repo, consumed by tag) (see `infra/README.md` and
`SECURITY.md`). `eks-lifecycle-up` runs Platform up → Apps (wait until every Flux
Kustomization has applied its fetched revision and is Ready, stable across two polls; fail at
a deadline) → Verify (in-cluster checks re-evaluated until a deadline rather than once, since
the cluster is still settling right after `up` — added 2026-12-07 after a one-shot DaemonSet
check failed while Karpenter removed a node). `eks-lifecycle-down` runs Apps (suspend Flux and prune, so load
balancers created by app Ingresses/Services are deleted before the VPC routes go;
placeholder) → Platform down → Verify. Key choices:

- **Separate CodeBuild stages**, not one script, for per-stage IAM (the apps and verify stages
  are read-only), retry-from-failed-stage, and visible state.
- **The runner image is the pipelines' source**, built from this repo's protected `main`, with
  every tool checksum-pinned. Inline buildspecs live in Terraform, so what runs with admin
  rights changes only through a reviewed `apply`. No webhooks, because the repo is public.
- **A shared DynamoDB lock** in the Terraform lock table (`lock.backend: dynamodb`). CodePipeline
  only serialises executions within one pipeline; the two pipelines and a laptop run must
  never overlap. A lock older than `stale_after` (3h, above the 2h CodeBuild timeout) counts as
  abandoned; `eks-lifecycle unlock --force` is the manual escape hatch.
- **The pipelines live outside `eks-prod`**, so `down` can never destroy its own automation.
  The CodeBuild roles get cluster access from `eks-prod`'s `access_entries/automation` (admin)
  and `access_entries/automation_readonly` (view), ordered like `access_entries/users`.
  `AmazonEKSViewPolicy` covers built-in kinds only, so the read-only role reads Flux's objects
  through RBAC: its access entry carries group `eks-lifecycle:flux-view`, bound by `eks-prod`
  `eks/rbac/flux_view` to get/list/watch on Flux's kinds (verified as the real role:
  Deployments readable, Kustomizations forbidden before this).
- **Schedules ship disabled.** Turning on unattended daily teardown is a deliberate act.

CodePipeline V2 was chosen over Step Functions: every stage is one linear CodeBuild run, and
the stage view is worth more here than Step Functions' richer branching.

**What the first pipeline runs taught** (2026-11-29/30; the run-by-run log is in
`SESSION.md`). Each of these held on a laptop by accident and failed in a clean runner:

- **Assume nothing about the runner's environment.** A fresh container has no kubeconfig, so
  every command that needs cluster access must establish it itself (`down` now does, as `up`
  already did via its readiness hook).
- **Test the lock against the real backend.** `Owner` is a DynamoDB reserved word; the fake
  command runner couldn't catch that, and a release failure discarded by `defer` turned it
  into "every later run is blocked". Release failures are now logged, and lock changes need a
  live acquire/release check.
- **A retry must re-plan.** After a partial apply, the saved plan is stale and Terraform
  refuses it; retrying the same plan file can never succeed. AWS eventual consistency (for
  example, releasing a NAT EIP right after its ENI disappears) needs seconds of backoff.
- **Teardown ordering includes controllers that own finalizers.** The EBS CSI driver must
  outlive the PVs it put `external-attacher` finalizers on. Any new add-on that puts
  finalizers on objects another unit owns needs the same reverse edge.

**Update, 2026-12-07: the runner image is rebuilt at the start of every run.** On 2026-12-06
an `eks-lifecycle-down` run used a runner image built on 2026-12-03 (rebuilding was a manual
step after merging). Its baked-in `lifecycle.yaml` predated the retain entries for two new
Secrets Manager units, so `down` treated them as disposable and tried to destroy them. The
platform role's `secretsmanager:DeleteSecret` deny refused both calls (CloudTrail shows only
the two denied attempts; both secrets are intact). The other units retained since that image
(`account/github_oidc`, `ecr/shop-product-portfolio`) had never been applied, so there was
nothing to destroy.

Decision: a **BuildRunner** stage now runs first in both pipelines (`hegarty/terraform`
`eks_lifecycle/pipelines` v1.1.0). It builds the image from this repo's `main` and pushes
`:latest`, which every later stage pulls, so a run can no longer use stale orchestration code
or config. It has its own role, which can only push to the runner repository. Rejected
alternatives: rebuilding on merge from GitHub Actions (more moving parts, and it adds a
trust path from GitHub into the account), and a drift check that fails the run (it detects
the problem but still needs a person to fix it). The cost is about 3-5 minutes per run.

**Update, 2026-12-29: Secrets Manager units are never destroyed, whatever `lifecycle.yaml`
says.** A pipeline `down` tried to destroy `workloads/commerce-intel/secrets/shopify_devmoto_ingestor`,
a unit added and applied on 2026-12-28 (eks-prod#52) without a matching retain entry here.
The runner was current this time; the gap was the config itself. The platform role's
explicit `secretsmanager:DeleteSecret` deny refused the call again (the secret, its value
and its Terraform state are intact) and the run stopped there.

Decision: retention of secrets no longer depends on someone remembering a YAML entry.
- `buildGraph` reads every discovered unit's `module_path`. A unit using the
  `secrets-manager` module is **protected**: a retained foundation, and left out of every
  down order, **including `--include-retained`**.
- The IAM deny stays as the second line of defence.
- `lifecycle.yaml` still lists each secret unit with its reason, for readers; a missing
  entry is now harmless.
- Mode 3 (full teardown) therefore never deletes secrets. Removing a secret is a deliberate,
  by-hand change in `eks-prod`, outside this tool.

Rejected: a validation that fails `down` when a secret unit isn't listed (it still stops a
teardown halfway and needs a person), and matching on the `secrets/` path (misses
`eks/persistent/grafana_admin_secret`).

**Same day: `up` repairs what a partial `down` leaves behind.** The next pipeline `up` failed:
Loki and kube-prometheus-stack timed out (Helm atomic, 10 and 15 minutes), and Keycloak and
Product Portfolio crash-looped. Both came from the `down` stopping halfway:
- it had released the Loki and Grafana PVCs (the pre-delete step for `static_pvs`) but
  stopped before destroying their PVs. The PVs stayed `Released`, still holding the deleted
  claims' uids, so the reinstalled charts' PVCs could never bind;
- it had destroyed the Pod Identity associations while the cluster kept running. Pods
  recreated in that window got no credentials (Pod Identity injects them only at pod
  creation) and still had none after `up` recreated the associations.

Decision: two post-apply hooks in `up`.
- After `persistent_volumes_unit`, any `Released` PV matching the persistent selector loses
  its claimRef `uid`/`resourceVersion`. Name and namespace stay, so only the intended claim
  can bind, and the volume's data is untouched.
- After every unit using the `eks/pod_identity` module, controller-owned pods of each
  associated service account that lack `AWS_CONTAINER_CREDENTIALS_FULL_URI` are deleted, so
  their controller recreates them with credentials. This step is best effort: it warns
  instead of failing `up`.

Both steps do nothing after a complete `down`, which destroys the PVs and the cluster.

The guardrails also tightened. The platform role can no longer delete OIDC or SAML providers,
or change their client IDs. It also cannot delete objects in, or change lifecycle/versioning
on, the retained data buckets listed in `protected_bucket_names`; before, it could not delete
those buckets but could still have emptied them. Lesson: **the guardrails are the backstop for
config drift, so every retained resource type needs a matching deny**, not just the ones that
exist on day one.

## Readiness and cleanup requirements

Bounded polling (`internal/…`'s `pollUntil` in `cmd/eks-lifecycle/readiness.go`), never a
fixed sleep, gates:

- **Cluster readiness**: `aws eks describe-cluster` until `ACTIVE`, then
  `aws eks update-kubeconfig` (idempotent, not a mutation of any AWS resource) — wired as a
  `PostApplyHook` on `infra.cluster_unit`.
- **Node readiness**: `kubectl get nodes` until at least one node is Ready — wired on
  `infra.node_group_unit`, gating every addon that needs a schedulable node (addressing the
  hidden-ordering gap above operationally, not just structurally).
- **Addon readiness**: already enforced by each Helm release's own `wait=true` inside
  `terraform apply` itself — no separate poll needed.
- **Teardown cleanup**: deleting the Karpenter manifest step waits for every
  Karpenter-managed EC2 instance to actually terminate (`aws ec2 describe-instances`,
  filtered by the `karpenter.sh/managed-by` tag) and for Kubernetes `LoadBalancer` Services
  to reach zero, **before** destroying the Karpenter IAM/SQS unit or the cluster itself —
  otherwise an EC2 instance or an NLB could be orphaned outside both Karpenter's and
  Terraform's control.
- **Update, 2026-12-14: teardown is bounded.** A PodDisruptionBudget that can never be
  satisfied (Keycloak, `minAvailable: 1`, once the NodePool is being deleted) made the
  Karpenter manifest delete wait until the build timed out. The NodePool now sets
  `terminationGracePeriod: 10m` (eks-prod), so a drain ends within 10 minutes; voluntary
  consolidation still respects PDBs. And when the cluster is already gone (a re-run of an
  interrupted `down`), the post-step skips the kubectl LoadBalancer-Service wait, which can
  only time out, and keeps the EC2-termination check.
- **Application data**: never deleted by default. Each app's `retention` note in
  `lifecycle.yaml` records what it owns (or doesn't) — all three real apps are stateless;
  their durable state lives in RDS/S3, independent of the pod's lifecycle.

## State, locking, interruption, and recovery

- **Terraform/Terragrunt state is authoritative**, full stop. `status`/`resume` check real
  state (an S3 `HeadObject` on the unit's known state-object key — works without
  `terragrunt init`, so it isn't blocked by the module-tag gap above) rather than trusting
  anything local.
- **Local execution history** (`internal/history`, JSON-lines, outside the repo by default)
  is explicitly a hint for `resume`, never proof. `resume` always re-derives the actual next
  step from real state; a stale or missing history file degrades it to "start from the
  beginning," not a crash.
- **Locking is local-machine-only** (`internal/lock`: a PID file with liveness-based
  staleness detection — a live PID's lock is never auto-stolen; a dead PID's lock is
  reclaimed automatically). This explicitly does **not** coordinate across machines. A
  future cloud runner needs a real distributed lock (a DynamoDB conditional write keyed by
  environment name is the natural fit) — `internal/orchestrator` depends only on a `Locker`
  interface, specifically so that swap doesn't touch orchestration logic.
- **Interruption** (SIGINT/SIGTERM): the in-flight subprocess is sent SIGINT (not SIGKILL)
  and given up to 30s to exit cleanly before a hard kill, so Terraform gets a chance to
  finish writing state rather than being cut off mid-write; the engine records the
  interrupted node and every node after it as `interrupted`, then releases the lock.
- **Saved plans**: `plan up`/`plan down` write a plan manifest (per-unit saved `.tfplan`
  file, repo commit SHA, timestamp). `up --plan DIR`/`down --plan DIR` verify the repo is
  still at that exact commit before applying — if it's moved, they refuse and ask for a
  fresh `plan`. Without `--plan`, `up`/`down` plan immediately before applying, within the
  same invocation — still "apply exactly what was just planned," just without a separate
  human review step in between.

## Secret handling

This tool introduces no new secrets of its own — it only shells out to already-authenticated
CLIs (`aws`, `kubectl`, `helm`, `git`). Existing application secrets
(`commerce-intel/shopify/devmoto`, `commerce-intel/sms-provider`, the Grafana admin
credential) stay exactly where `eks-prod`/`shop_docs` already put them: AWS Secrets Manager,
populated out-of-band, referenced by ID only. `doctor`/`status` check secret *existence*
(`aws secretsmanager describe-secret`) and never fetch a secret's value.

## Laptop execution and future scheduled execution

Evaluated directly against Lambda's constraints:

- **Duration**: a full `up` can exceed Lambda's 15-minute hard cap (EKS cluster creation
  alone runs 10-15 minutes; each Helm addon has its own `wait=true` timeout up to 900s; then
  app deploys) — a single invocation cannot hold the whole lifecycle.
- **State across invocations**: this tool's local lock/history files don't survive a fresh
  Lambda container — a cloud runner needs that state moved to DynamoDB, which
  `internal/orchestrator`'s `Locker`/`HistoryStore` interfaces are built to allow without
  touching engine logic.
- **Packaging**: bundling `terraform`/`terragrunt`/`kubectl`/`helm`/`aws` CLI needs a
  container-image Lambda (or a different runner) — meaningful extra packaging work.
- **Conclusion: a direct Lambda runner is unsuitable.** Recommended shape, not built now:
  EventBridge Schedule → a small Lambda dispatcher → Step Functions → an ECS Fargate (or
  CodeBuild) task running this same binary (`eks-lifecycle up --non-interactive --yes`) in a
  container image with the tools bundled, pinned repo revisions fetched at task start
  (`eks-prod` at a specific commit; `hegarty/terraform` via its real tagged refs —
  `$MODULE_SOURCE` would be unset in that runner, unlike this laptop's local-iteration
  default), a DynamoDB-backed lock/history store, and Secrets Manager for anything that
  runner itself needs credentials for.

`internal/orchestrator` has no laptop-specific paths and no direct dependency on
`internal/runx`/`terragrunt`/`k8s`/`awscli` — those are wired in by `cmd/eks-lifecycle` via
interfaces — specifically so it's the part of this program a future non-laptop runner would
reuse unchanged.

**Update, 2026-12-14: runner performance.** Measured on the CodeBuild runner: one `up`
took 38 minutes, PlatformUp 30, of which the EKS control plane (13 min) is AWS's own
floor. Most of the rest was each Terragrunt unit downloading the same providers: the AWS
provider was installed 92 times at ~85 s each. Decision: the runner image carries a
**read-only provider mirror** of the exact versions eks-prod resolves, built and
signature-verified at image build time, with a CLI config that serves those providers only
from it (any other provider still comes from the registry). A read-only mirror was chosen
over a shared `TF_PLUGIN_CACHE_DIR` because parallel `terraform init` runs race on a
writable cache. A version the mirror lacks fails `init` loudly; the fix is to add it.
With downloads gone, parallelism rose from 8 to 16, on LARGE builds (8 vCPU, 15 GB) so 16
Terraform processes with the AWS provider loaded fit in memory. Rejected: keeping the EKS
control plane up to skip its 13 minutes (about $73 a month, against the goal of paying
nothing while down).

## Alternatives considered

- **`run-all`** instead of per-unit sequential execution: rejected — this repo's
  `dependency` blocks have no `mock_outputs`, so a fresh, cold `run-all apply` across units
  whose dependencies haven't been applied yet would fail outright; sequential execution in
  computed topological order is not just simpler, it's required here.
- **Hand-parsed HCL for the dependency graph**: rejected in favor of
  `terragrunt find --dag --json --dependencies` — Terragrunt already solves this correctly,
  offline, without needing module sources to resolve; re-implementing it would be a second,
  divergence-prone source of truth.
- **A CLI framework (cobra/urfave)**: rejected in favor of a manual `switch`+stdlib `flag`
  dispatch, matching the closest existing analog in this user's other repos
  (`github_policy-as-code`), keeping dependencies to just `gopkg.in/yaml.v3`.
- **GitOps-style reconciliation** as the app deploy mechanism: not applicable today — no
  GitOps controller exists in this stack; revisit if one is introduced.

## Consequences

- A real `up` cannot succeed yet — two blocking gaps exist today (the placeholder admin ARN,
  no AWS profile for the target account), both outside this tool's ability to fix for the
  user, both clearly surfaced by `doctor`.
- Application deployment is fully wired (manifest schema, graph integration, skip-not-fail
  behavior, tests) but cannot deploy anything real until `shop_ingestor`/`shop_analytics`/
  `shop_notifier` gain Helm charts/manifests — tracked as `status: not_ready`, not hidden.
- The Karpenter-node-drain and load-balancer-cleanup waits are wired to one specific node ID
  (`infra.karpenter_manifest`) rather than a fully generic hook mechanism — a deliberate,
  documented simplification matching this repo's actual (single-cluster, single-Karpenter-
  manifest-step) shape; a second, differently-shaped environment would need either a second
  `lifecycle.yaml` convention or a more generic hook declaration.

## Unresolved / open decisions

- Exact Mode 1 ("scale to zero, keep control plane") CLI surface (`down --mode=scale`) is
  described but not implemented — add if/when it's actually wanted; it saves the least of
  the three modes.
- Redpanda's data durability across a Mode 2 teardown (see the dated update under "Up/down
  semantics and retained resources" above) — the static-`PersistentVolume`/`Retain`-policy
  mechanism is chosen but not yet designed or implemented.
- Whether to add `lifecycle { prevent_destroy }` to the retained modules in
  `hegarty/terraform` itself (RDS, S3 raw archive, Secrets Manager) as a second, Terraform-
  side safeguard beyond this tool's own retention tier — out of scope for this repo, worth
  raising against that repo separately.
- The real org-admin SSO role ARN to replace `access_entries/users`'s placeholder, and the
  AWS profile name/config for account `868150784168` — both require the user's own AWS
  Identity Center setup; this tool documents how to resolve them, not what they are.
