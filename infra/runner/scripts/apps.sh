#!/usr/bin/env bash
# Apps stage. Application deployment is GitOps (Flux): after `up`, the
# cluster itself reconciles the apps from hegarty/eks-prod-gitops, so this
# stage deploys nothing - it WAITS for that convergence.
#
#   up:   wait until every Flux Kustomization has applied the revision it
#         last fetched and reports Ready, stable across two consecutive
#         polls (so Kustomizations the root one creates are seen too); fail
#         at the deadline. Runs as the read-only role: it reads Flux's
#         objects through RBAC (eks-prod eks/rbac/flux_view) and can't
#         trigger a reconcile, so it relies on Flux's own interval.
#   down: PLACEHOLDER. Before the platform teardown it must suspend Flux,
#         delete the app Kustomizations (prune: true) and wait until their
#         AWS load balancers are gone - that needs write access, so it is
#         deferred until the first app that owns a load balancer (none yet).
set -euo pipefail

direction="${1:?usage: apps.sh up|down}"
case "$direction" in
  up) ;;
  down) echo "apps down: no application owns a load balancer yet - nothing to tear down (pruning deferred, see header)"; exit 0 ;;
  *) echo "usage: apps.sh up|down" >&2; exit 2 ;;
esac

CLUSTER="${CLUSTER_NAME:?CLUSTER_NAME must be set}"
REGION="${AWS_REGION:?AWS_REGION must be set}"
TIMEOUT="${APPS_WAIT_TIMEOUT_SECONDS:-900}"
POLL="${APPS_POLL_SECONDS:-15}"

aws eks update-kubeconfig --name "$CLUSTER" --region "$REGION" >/dev/null

# Prints one line per Kustomization that hasn't converged (empty = all
# converged). Converged: the controller has seen the current spec
# (observedGeneration), applied what it last attempted, and is Ready.
pending() {
  jq -r '.items[]
    | . as $k
    | ([.status.conditions[]? | select(.type=="Ready")][0]) as $r
    | select(
        ($r.status // "") != "True"
        or (.status.observedGeneration // -1) != .metadata.generation
        or (.status.lastAppliedRevision // "") == ""
        or (.status.lastAppliedRevision != .status.lastAttemptedRevision)
      )
    | "\($k.metadata.namespace)/\($k.metadata.name): \($r.reason // "NoStatus") \(($r.message // "") | gsub("\n"; " ") | .[0:200])"'
}

deadline=$(( $(date +%s) + TIMEOUT ))
stable=0
last=""
while true; do
  if ks=$(kubectl get kustomizations.kustomize.toolkit.fluxcd.io -A -o json 2>&1); then
    total=$(echo "$ks" | jq '.items | length')
    notready=$(echo "$ks" | pending)
    if [ "$total" -ge 1 ] && [ -z "$notready" ]; then
      stable=$((stable + 1))
      if [ "$stable" -ge 2 ]; then
        echo "apps up: all $total Flux Kustomizations applied and Ready:"
        echo "$ks" | jq -r '.items[] | "  \(.metadata.namespace)/\(.metadata.name) @ \(.status.lastAppliedRevision)"'
        exit 0
      fi
      last="all $total Ready; confirming on the next poll"
    else
      stable=0
      if [ "$total" -eq 0 ]; then last="no Flux Kustomizations found (is Flux installed?)"; else last="$notready"; fi
    fi
  else
    # Unreadable (RBAC, API not ready): keep waiting, report it at the deadline.
    stable=0
    last="cannot read Flux Kustomizations: $(echo "$ks" | head -1)"
  fi

  if [ "$(date +%s)" -ge "$deadline" ]; then
    echo "apps up: FAIL - Flux did not converge within ${TIMEOUT}s:" >&2
    echo "$last" | sed 's/^/  /' >&2
    exit 1
  fi
  echo "waiting (${POLL}s): $(echo "$last" | paste -sd ';' -)"
  sleep "$POLL"
done
