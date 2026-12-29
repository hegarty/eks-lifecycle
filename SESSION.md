# SESSION.md — running context for Claude

Read this first if picking up this project cold. Living document — update it at meaningful
milestones and before ending a session. Never store credentials, tokens, sensitive Terraform
outputs, or raw state here.

**Update 2026-12-29 — secrets are never destroyed.** A pipeline `down` failed at
`workloads/commerce-intel/secrets/shopify_devmoto_ingestor` (added in eks-prod#52 on
2026-12-28 without a retain entry here). The IAM DeleteSecret deny refused it; the secret is
intact and still in Terraform state. Fix (`fix/never-destroy-secrets`): every unit using the
`secrets-manager` module is protected and never in a down order, even with
`--include-retained` (ADR.md, "Update, 2026-12-29"). Checked against the real eks-prod
tree: the old binary with the old config queued the unit as disposable; the new binary,
even with the old config, queues no secret unit in either order (0 of 21). The interrupted
`down` stopped partway through; re-run it after this merges (BuildRunner rebuilds the image
from `main`).

The `up` after that partial `down` then failed on Loki and kube-prometheus-stack. Their PVs
were left `Released` with dead claim uids, and Keycloak and Product Portfolio pods had no
Pod Identity credentials. Fixed live on 2026-12-29, with the owner's approval: the two PVs
were patched to drop the claim uid, and the apps were rolled out again (all five healthy).
The same branch adds `up` hooks that do both automatically (ADR.md, "Same day").

**Status as of 2026-12-14**: the full teardown/rebuild cycle is **automated and running in
AWS CodePipeline**; the cluster is currently **down**. The latest changes (DevMoto identity
units, ephemeral public edge, teardown fixes, provider mirror + parallelism 16) are under
"2026-12-12/14" below. Status as of 2026-11-30 follows. This repository is public (`hegarty/eks-lifecycle`, protected by
`hegarty/github_policy-as-code` rulesets); the pipelines are deployed from `infra/` using
modules from `hegarty/terraform`. Both directions have been validated end to end, first
from a laptop and then from the pipelines themselves - see "Pipeline validation" below.

The sections between here and "Pipeline validation" are the project's earlier history
(first bring-up, the resume bug); they're kept as a record, not as current instructions.

## Objective and constraints

Build a Go CLI (`eks-lifecycle`) that orchestrates `eks-prod`'s (a Terragrunt-managed shared
EKS cluster) infrastructure and application lifecycle from a laptop —
`up`/`down`/`status`/`resume`/`doctor`/`graph`/`plan` — using Terragrunt itself as the
dependency source of truth, never applying anything without a saved, reviewed plan, never
auto-rolling-back a failure, and designed (not built) to later run from a scheduled non-
laptop runner. Full rationale: [`ADR.md`](ADR.md).

## Decisions and approval status

- Plan approved by the user on 2026-10-11, with one change made mid-review: this tool lives
  in its **own new repo** (`~/projects/hegarty/eks-lifecycle`), not inside `eks-prod` as the
  original brief assumed. Accepted, implemented.
- Everything in `ADR.md` is **Accepted** — nothing left in Proposed state.

## The real bug found this session — `determineResumePoint` trusted the wrong signal

This is the single most consequential finding since the tool was built, and the reason
`resume` repeatedly skipped past units that had actually failed partway through.

**The bug**: `cmd/eks-lifecycle/resume.go`'s `determineResumePoint` decided where to resume
by checking whether a Terragrunt unit's S3 state **object merely existed**
(`awscli.ObjectExists`). A unit acquires a state object the moment *any* apply first
touches it — succeeded or not. A partially-failed apply (one resource created, the next one
erroring) still leaves a real state object behind, so this check could never distinguish
"fully converged" from "touched once, partially broken." In practice this meant: fix a
unit's config, run `resume`, and resume would silently skip straight past the very unit you
just fixed, because its state object already existed from the earlier failed attempt. This
happened repeatedly before it was root-caused — `access_entries/users` and
`addons/karpenter` both got skipped this way, requiring a manual `terragrunt apply` outside
the tool to actually create the missing resources.

**The fix**: `determineResumePoint` now actually **replans** each Terragrunt unit (the same
`terragrunt plan -detailed-exitcode` the engine already runs during a normal `up`/`down`)
and uses the real `HasChanges` result, not object existence. `Up()`/`Down()` themselves were
already correct — the bug was isolated entirely to picking the wrong starting point. Manifest
and application nodes still fall back to the last recorded history status (no Terraform
state exists for them to replan against) — a known, accepted weaker signal, unchanged.

**Test coverage added**: `cmd/eks-lifecycle` had **zero test files** before this — exactly
the kind of gap that let this ship unnoticed while every `internal/*` package has fake-runner
tests. Added `resume_test.go` with a `fakeUnits` executor and three cases, including a direct
regression test reproducing the exact failure mode (history falsely claims a unit succeeded;
a real replan says otherwise; resume must stop there, not skip past it).

**Not yet fixed, same root pattern**: `cmd/eks-lifecycle/status.go` uses the identical
`ObjectExists` heuristic to report whether a unit is "done." Lower severity (read-only, so
wrong output rather than wrong action), explicitly deferred rather than forgotten — ask
before assuming it's fine to leave.

**Uncommitted right now**: `cmd/eks-lifecycle/resume.go` (the fix) and
`cmd/eks-lifecycle/resume_test.go` (new). `make ci` is green. Nothing has been committed to
git in this repo yet — still `git init`'d locally only, no GitHub remote.

## Repository structure and important paths

```
eks-lifecycle/                (this repo)
  cmd/eks-lifecycle/           main.go + one file per subcommand
  internal/
    config/                    lifecycle.yaml schema + validation
    tgraph/                    graph build, toposort, cycle detection, reverse order
    terragrunt/                exec wrapper: discover/plan/apply/output, module-ref parsing
    awscli/                    exec wrapper: sts/s3api/dynamodb/secretsmanager/eks/ec2
    k8s/                       exec wrapper: kubectl/helm
    runx/                      Runner interface + real exec.Cmd + FakeRunner (all tests use this)
    lock/                      local PID-file lock (same-machine only)
    history/                   JSON-lines execution history (hint only, never authoritative -
                               see the resume bug above for exactly what "hint only" means)
    apps/                      application manifest -> deploy/readiness/teardown execution
    orchestrator/              the up/down/resume engine
  lifecycle.yaml                real manifest for eks-prod (not a template)
  ADR.md, README.md, Makefile, .gitignore

~/projects/hegarty/eks-prod/    the Terragrunt repo this tool operates on — see its own
                                 SESSION.md for the full infrastructure-side bring-up account
~/projects/hegarty/terraform/   reusable Terraform modules eks-prod's units reference - also
                                 picked up real bug fixes this session (missing depends_on,
                                 a dead postrender wiring, create_before_destroy), see
                                 eks-prod's SESSION.md for the full list
~/projects/hegarty/shop_docs/   the authoritative runbook/ADRs for the commerce-intel
                                 platform this cluster hosts
~/projects/hegarty/shop_{ingestor,analytics,notifier}/
                                 the three application repos — still no Helm charts/manifests
                                 as of this writing; unchanged from original assessment
```

## Discovered tool versions (this machine, at implementation time)

terragrunt 0.77.22, terraform 1.11.4, kubectl v1.32.2 (client), helm v3.18.5, aws-cli
2.27.2, go 1.25.14 (asdf). `$MODULE_SOURCE` = a local `hegarty/terraform` checkout
is set in this shell's profile — the normal local-iteration mode per `eks-prod`'s own
`root.hcl`/`docs/terraform-versioning.md`. This means Terraform module **git tags are
inert** in this environment — `?ref=<tag>` is ignored in favor of whatever's on disk at
`$MODULE_SOURCE`. Several modules `eks-prod` references were never actually tagged in
`hegarty/terraform`; this doesn't matter here, but would block a clean-checkout/CI run.

## Infrastructure dependency order

Not reproduced here — it's generated at runtime from the repo itself
(`terragrunt find --dag --json --dependencies`, merged with `lifecycle.yaml`'s overrides).
Run `./eks-lifecycle graph` for the current real order; see `ADR.md`'s "Dependency ordering"
section for the hidden-edge/retention rationale behind every override in `lifecycle.yaml`.
Three new Terragrunt units were added to `eks-prod` this session
(`addons/karpenter_crds`, `addons/pod_identity_agent`, `addons/ebs_csi/{role,addon}`) —
`graph` auto-discovers these; nothing in `lifecycle.yaml` needed to change for them.

## Application repositories and deployment methods

`shop_ingestor`/`shop_analytics`/`shop_notifier`: still `status: not_ready` — no Helm
chart/Kubernetes manifests exist yet anywhere for these three. `up` skips them with a
warning; unchanged from the original assessment.

Retained units added 2026-12-06 (#12, #14): `account/github_oidc` (GitHub Actions OIDC
provider — every CI push role trusts its ARN), and for `shop_product_portfolio`
`ecr/shop-product-portfolio`, `secrets/shopify_devmoto_portfolio`,
`secrets/product_portfolio_operators`. Its Pod Identity role stays disposable like the
other services'. `graph` confirmed: provider first in `up`, none of these in `down`.

**Two traps hit on 2026-12-06/07:**
- `lifecycle.yaml` is baked into the runner image. A `down` on an image built before two
  retain entries tried to destroy the newly retained secrets; the platform role's guardrail
  refused the deletes, so nothing was lost. Fixed by #16: a BuildRunner stage rebuilds the
  image from `main` at the start of every run, so merged retain entries apply to the next run.
- Units the platform role is denied by design (identity plane: OIDC/SAML providers, IAM
  users and keys, SSO) fail `up`. `account/github_oidc` is applied once by a human; the
  pipeline then sees "No changes". Possible improvement: mark such units in
  `lifecycle.yaml` so `up` verifies they exist instead of trying to create them.

## Validation performed

- `make ci` (gofmt check, `go vet`, build, full test suite) — green, including the new
  `resume_test.go` coverage.
- **Real `up`/`resume` runs against the real, live `868150784168` account** — not just
  read-only checks anymore. Successfully brought up: networking, EKS cluster, IAM, Cilium,
  cert-manager, the pod-identity-agent and EBS CSI add-ons, Karpenter, the observability
  stack (`kube-prometheus-stack`, Loki, OTel Collector), and — as of 2026-11-27 — the full
  Redpanda stack, broker and console both. Each real failure encountered along the way was a
  genuine infrastructure/chart/AWS-networking bug (cataloged in `eks-prod`'s `SESSION.md`),
  not a tooling problem — except the resume bug above, which is a tooling problem and is now
  fixed.
- `redpanda-console` was the last holdout, resolved 2026-11-27. Root cause had nothing to do
  with this tool, Terragrunt, or Helm — it was a Karpenter/security-group mismatch at the AWS
  layer (full writeup in `eks-prod/SESSION.md`). `resume` has not yet been re-run since that
  fix landed; next real exercise of this tool should pick up from
  `access_entries/karpenter_node` onward.

## Pipeline validation (2026-11-29/30)

`eks-lifecycle-down` then `eks-lifecycle-up`, started by hand via
`aws codepipeline start-pipeline-execution`, exactly as a schedule would. Six runs; every
failure was a real bug, fixed through a PR, the runner image rebuilt, and the run (or just the
failed stage) repeated. **Result: both pipelines pass end to end, verified.**

| Run | Result | Cause → fix |
|---|---|---|
| 1 | PlatformDown failed | Fresh CodeBuild container has no kubeconfig; `down` never wrote one → `down` now runs `update-kubeconfig` when the cluster is ACTIVE, and skips kubectl steps when it's gone (#3) |
| 2 | PlatformDown refused | Run 1's DynamoDB lock was never released: `Owner` is a DynamoDB reserved word, and the release error was swallowed → expression attribute name, release failures logged (#4). Verified against real DynamoDB, not just the fake runner |
| 3 | PlatformDown failed | NAT EIP release raced EC2's own ENI cleanup (`InvalidNetworkInterfaceID.NotFound`); retry would have reused a stale saved plan → classified transient, and every retry now re-plans before applying, 10s/20s backoff (#6) |
| 4 | PlatformDown failed | PV deletes hung on `external-attacher/ebs-csi-aws-com` finalizers: the parallel teardown removed the EBS CSI driver first → `static_pvs` now ordered after `ebs_csi/addon` (#7). Stuck run recovered by hand: every PV was Retain, volume `available`, no VolumeAttachment |
| 5 | **down: all 4 stages passed** | VerifyDown: cluster gone, 0 NAT gateways, 0 node-group/Karpenter instances, all 5 persistent volumes present and `available` |
| 5 | up: PlatformUp + AppsUp passed, VerifyUp failed | (a) VerifyUp listed Nodes, which the read-only role's `AmazonEKSViewPolicy` can't (cluster-scoped); `AmazonEKSAdminViewPolicy` would also expose Secrets → node health from EC2 + all-DaemonSets-ready instead (#9). Retried only the VerifyUp stage: permissions fine. (b) It then caught a real fault: Prometheus OOMKilled at 1Gi replaying its WAL from the persistent volume → eks-prod#26 (1Gi/2Gi) |
| 6 | **up: all 4 stages passed** | Re-run on the live cluster, idempotent: 51 steps, only 2 in-place changes (the Prometheus fix, plus the node group's known perpetual launch-template diff). VerifyUp: ACTIVE, running node, 5/5 PVCs re-bound via `ebs-static`, every Deployment/StatefulSet/DaemonSet ready; Prometheus 0 restarts at 2Gi |

The failure-alert path was proven by run 1: the EventBridge rule fired and SNS published
(no subscriber yet - see Next steps).

## 2026-12-07: stages wait instead of checking once

- The 22:55 `up` failed VerifyUp: an otel-agent DaemonSet pod was bound to a node Karpenter
  then removed, so `numberReady < desiredNumberScheduled` for a few minutes. Retrying the
  stage passed. `verify-up.sh` now re-evaluates the in-cluster checks every 15 s until they
  all pass or `VERIFY_TIMEOUT_SECONDS` (600) expires; the AWS checks stay one-shot.
- `apps.sh up` is real: it waits (`APPS_WAIT_TIMEOUT_SECONDS`, 900) until every Flux
  Kustomization is Ready with `lastAppliedRevision == lastAttemptedRevision` and a current
  `observedGeneration`, on two consecutive polls (so children the root creates are seen).
  Verify also checks Kustomizations are Ready, and an unreadable Flux is a failure.
- The read-only role **could not read Flux objects** (probed as the real role in a one-off
  `eks-lifecycle-verify-up` build; `kubectl auth can-i --as` gives misleading answers for
  EKS access policies). Fixed by RBAC in `eks-prod` (`eks/rbac/flux_view`, listed in
  `lifecycle.yaml` after the API access entries). Merge order: terraform#28 → tags →
  eks-prod#36 → this.
- `internal/runnerscripts` tests both scripts against fake `aws`/`kubectl` (8 tests).

## 2026-12-12/14: DevMoto identity, ephemeral edge, teardown fixes, speed-up

**lifecycle.yaml / ordering**
- #19: identity units retained: certificate, SES, ECR repos, GitHub OIDC roles, secret
  shells (shop_docs ADR-0019). #20: Flux after the AWS Load Balancer Controller, the
  controller after the system node group, Cilium and the Pod Identity agent.
- #21: the VPC's internet gateway and public route are retained (free). The first `down`
  with a retained ALB failed: the ALB's public IPs blocked detaching the IGW, and the
  public route was already gone, so the hostnames hung.
- #22: **ephemeral edge.** `workloads/identity/edge` (ALB + WAF) is disposable again, and
  the new `workloads/identity/dns` writes the four DevMoto hostnames as alias A records in
  the management account's zone through role `eks-prod-devmoto-edge-records` (landingzone;
  limited by Route 53 condition keys to exactly those names, A/AAAA). Flux depends on
  `identity/dns`. The first `down` (2026-12-14) removed records + ALB + WAF with the
  platform role assuming that role cross-account.

**`down` incidents on 2026-12-13/14 and their fixes**
1. **Hung until the build timeout (45 min) with no error in the log.**
   `manifest:karpenter-crds` (`kubectl delete` on the NodePool) waited for Karpenter to
   drain its last node; Keycloak's PDBs (`minAvailable: 1`) blocked it, because the evicted
   replica had nowhere to go once the NodePool was gone. Unblocked by hand (deleted the two
   PDBs). Fix: eks-prod#42, NodePool `terminationGracePeriod: 10m`.
2. **Next run: exit 3, lock held.** The killed build never released the DynamoDB lock.
   Released with `eks-lifecycle unlock --force` after confirming no build was running.
3. **NAT EIP release failed** (`InvalidNetworkInterfaceID.NotFound`): AWS eventual
   consistency after deleting the NAT gateway; the 3 retries came within a minute.
4. **Re-run after the cluster was gone failed** at the Karpenter post-step, waiting 5 min
   via kubectl for LoadBalancer Services. Fix: #24 (that wait runs only when the cluster is
   reachable; the EC2 check always). Teardown finished with a local destroy of
   `networking/nat` (only the EIP left); the next pipeline `down` passed.

**Speed-up (2026-12-14)**
- Baseline `up`: 38 min wall clock (BuildRunner 1.5, PlatformUp 30, AppsUp 1, VerifyUp 5).
  Critical path: EKS control plane 13 min, system node group 4.5. But the AWS provider was
  installed **92 times** (~85 s each), about 2 of the ~2.4 hours of combined unit time.
- #25: the runner image mirrors the exact provider versions eks-prod resolves (aws 5.100.0
  and 6.75.0, helm 2.17.0, kubernetes 2.38.0, random 3.9.1); `/etc/terraformrc`
  (`TF_CLI_CONFIG_FILE`) serves those four only from `/opt/terraform/providers`. Tested
  offline in a linux/amd64 build: init ~4 s. **Bump:** a unit needing another version fails
  `terraform init`; add it to the Dockerfile ARGs.
- #26 + terraform `eks_lifecycle/pipelines/v1.2.0`: `parallelism = 16`, platform builds on
  `BUILD_GENERAL1_LARGE` (8 vCPU / 15 GB). Applied with the owner's SSO role (the platform
  role may not change its own pipelines); `main` plans clean.
- Not measured yet: the first `up` with both. Expected roughly 20–25 min.

## Known issues and gaps

- **No alert subscriber yet.** Failures publish to SNS topic `eks-lifecycle-pipeline-alerts`,
  but nobody is subscribed (emails are never committed). See `infra/README.md`.
- **Schedules are disabled** on purpose - enabling unattended daily teardown is a deliberate
  decision (`schedules_enabled` in `infra/live/us-east-1/pipelines`).
- **Apps `down` is still a placeholder** (suspend Flux, prune, wait for load balancers). It
  needs write access, which the read-only apps role doesn't have. Apps `up` waits for Flux
  (2026-12-07). Consequence seen 2026-12-13: apps (Keycloak with PDBs) are still running
  when PlatformDown deletes Karpenter; now bounded by the NodePool's 10-minute
  `terminationGracePeriod`, but prune-first is still the right fix.
- **`status` reads the file lock, not the configured DynamoDB lock** (`status.go` calls
  `lock.Peek(lockPath(cfg))`), so it can say "not held" while a pipeline holds the real
  lock (2026-12-14). `unlock --force` does use the DynamoDB lock.
- **A killed build leaves the DynamoDB lock held** until `stale_after` (3h) or a manual
  `unlock --force`.
- **Platform builds ran with a 45-minute timeout** although the CodeBuild projects and
  `platform_timeout_minutes` say 120 and the pipeline action doesn't override it (seen on
  `up` 2026-12-13 and the timed-out `down`). Cause not found yet.
- **The runner image is rebuilt on every pipeline run** (BuildRunner, ~1.5 min, a bit more
  with the provider mirror), even when eks-lifecycle `main` hasn't changed.
- `resume` does not get the `down` kubeconfig preparation; pipelines don't use `resume`, so
  this only matters for manual runs on a machine without a kubeconfig.
- `status.go` still uses the `ObjectExists` heuristic that `resume.go` once had (see the bug
  write-up above).
- Dependabot PRs for the policy-generated workflows' Actions versions are open; those pins are
  owned by `hegarty/github_policy-as-code`, so bump them there rather than ad hoc.
- `hegarty/github_policy-as-code` doesn't manage private vulnerability reporting; it was
  enabled on this repo by hand so `SECURITY.md`'s reporting instructions are accurate.

## Next steps

0. Measure the first `up` with the provider mirror and parallelism 16 (same breakdown as
   2026-12-14: stage times, slowest units, provider installs).

1. Subscribe an email (or chat webhook) to the alerts topic.
2. Decide the schedule (defaults: up weekdays 11:00 UTC, down weekdays 00:00 UTC) and set
   `schedules_enabled = true`.
3. GitOps: ~~install Flux~~ (done, `eks-prod` addons/flux); ~~apps `up` waits for Flux~~
   (2026-12-07). Remaining: apps `down` suspend/prune, then remove the unused
   application-step code from the engine.
4. Delete the pre-automation safety EBS snapshots (tag
   `purpose=eks-lifecycle-pre-automation-safety`) after a few more clean cycles.
5. Make `status` read the configured lock backend; find the 45-minute build timeout.
6. Further speed-ups considered, not done: skip the runner rebuild when `main` is
   unchanged; a faster `down` that forgets in-cluster-only units instead of uninstalling
   them (keeping Karpenter EC2, PVC release and DNS cleanup); fold VerifyUp into
   PlatformUp.

## Safe commands for continuing

Read-only, safe anytime:

```bash
make ci
./eks-lifecycle graph --repo ../eks-prod
./eks-lifecycle graph --down --repo ../eks-prod
aws codepipeline get-pipeline-state --name eks-lifecycle-up
```

**Mutating** - only with the owner's go-ahead: `up`, `down`, `resume`, `unlock --force`,
starting either pipeline, and any `terragrunt apply` under `infra/`. A clean exit code isn't
proof: VerifyUp/VerifyDown (or the equivalent `kubectl`/`aws` checks) are.

After a change merges to `main`, rebuild the runner image or the pipelines keep running the
old binary: `aws codebuild start-build --project-name eks-lifecycle-runner-image`.
