# SESSION.md — running context for Claude

Read this first if picking up this project cold. Living document — update it at meaningful
milestones and before ending a session. Never store credentials, tokens, sensitive Terraform
outputs, or raw state here.

**Status as of 2026-11-27**: no longer a local-only, unexercised build. This tool has now
driven `eks-prod`'s entire real first bring-up end to end — repeated `up`/`resume` runs
against live AWS, across several days, surfacing (and fixing) a real orchestrator bug plus a
long tail of real infrastructure bugs in the repos it operates on. The cluster is now fully
healthy, including the last holdout (`redpanda-console`, fixed 2026-11-27 — root cause
turned out to be a Karpenter/security-group mismatch, nothing to do with this tool). See
`eks-prod`'s own `SESSION.md` for the full infrastructure-side account; this file covers
what changed in **this** tool specifically, and this tool's own next goal (see bottom).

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

## Known issues and blockers

The two blockers this file previously listed (placeholder admin ARN, no AWS profile for
`868150784168`) are **both resolved** — don't re-check them, they're done. Same for
`redpanda-console` — see above.

No currently-known real blocker. `resume` just hasn't been re-run against the now-fixed
cluster yet.

Known tooling gap, not yet fixed: `cmd/eks-lifecycle/status.go` shares the exact same
`ObjectExists`-based heuristic that `resume.go` had — see the bug writeup above.

## Next major goal: nightly full teardown/rebuild to save cost

Not started — explicitly deferred until the project reaches this point in its own evolution,
not a current blocker for anything. **The real decision record lives in `ADR.md`** ("Up/down
semantics and retained resources", 2026-11-27 update, plus a matching entry under
"Unresolved / open decisions") — this is a durable architectural decision, not a status
note, so it belongs there, not duplicated here. Short version: Mode 2 (the existing default
`down`) was reconfirmed as the right choice; the real open gap is that Redpanda's PVC
(added to this architecture after the ADR was originally written) doesn't survive it today,
and the chosen fix is a standalone, `Retain`-policy EBS volume — not yet designed or built.

**Also worth knowing going in**: `eks-lifecycle down` has never been run for real against
live infra this entire project — only `up`/`resume`/`plan`. Whenever this work starts, that
will be its first genuine real-world exercise, same "don't assume, verify" discipline as
everywhere else in this project's history so far.

## Next concrete steps

1. `./eks-lifecycle resume --repo ~/projects/hegarty/eks-prod --yes` — the cluster is fully
   healthy now (see above); this should continue cleanly through
   `access_entries/karpenter_node` and beyond. Verify the first couple of units it picks up
   regardless, same discipline as everywhere else this session.
2. Decide whether to fix `status.go`'s identical `ObjectExists` gap now or defer it.
3. Commit the uncommitted work in this repo (`resume.go`, `resume_test.go`) and in
   `eks-prod`/`hegarty/terraform` (see `eks-prod/SESSION.md` for the full list) — nothing
   from this entire session has been committed anywhere yet.
4. Once things are stable, consider actually pushing this repo to GitHub — it's been
   real-world validated now, not just locally built against read-only checks.
5. Whenever `shop_ingestor`/`shop_analytics`/`shop_notifier` gain real Helm
   charts/manifests: fill in their `deploy`/`readiness`/`teardown` in `lifecycle.yaml` and
   flip `status` to `ready`.
6. The nightly-teardown goal above, whenever the project is ready for it — not urgent, but
   don't lose the design intent in the meantime.

## Safe commands for continuing

Read-only, safe to run anytime:

```bash
cd ~/projects/hegarty/eks-lifecycle
make ci
./eks-lifecycle doctor
./eks-lifecycle graph
./eks-lifecycle graph --down
./eks-lifecycle status   # still trusts the same stale ObjectExists signal - see above
```

`plan up`/`plan down` are also non-mutating (they only write local `.tfplan` files).
**`up`/`down`/`resume` actually mutate infrastructure** — this is no longer a hypothetical
caveat, they have genuinely been applying real changes to account `868150784168` this
session. Don't run any of them without the user's explicit go-ahead, and given the resume
bug's history, don't assume a clean exit code means everything downstream actually
converged — spot-check with `kubectl`/`aws` directly, the same discipline used throughout
this session.
