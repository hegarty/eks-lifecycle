#!/usr/bin/env bash
# Apps stage - PLACEHOLDER.
#
# Application deployment is GitOps (Flux): after `up`, the cluster itself
# reconciles the apps from Git, so this stage will WAIT for and VERIFY that
# convergence rather than deploy anything:
#   up:   flux reconcile source git <apps-repo>; then wait until every app
#         Kustomization reports Ready (bounded timeout) - fail otherwise.
#   down: flux suspend; delete the app Kustomizations (prune: true) so Flux
#         removes everything it created, including Ingresses/LoadBalancer
#         Services; wait until their AWS load balancers are gone - BEFORE the
#         platform teardown removes the cluster and NAT.
#
# Until the apps have charts and Flux is installed, it only records that
# there is nothing to do. Kept as a real stage so the pipeline shape (and
# its IAM/role boundaries) doesn't change when apps arrive.
set -euo pipefail
direction="${1:?usage: apps.sh up|down}"
case "$direction" in
  up|down) echo "apps $direction: no applications are configured yet (GitOps/Flux pending) - nothing to do" ;;
  *) echo "usage: apps.sh up|down" >&2; exit 2 ;;
esac
