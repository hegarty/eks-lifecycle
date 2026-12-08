#!/usr/bin/env bash
# Post-`up` verification, run by the up pipeline's Verify stage with a
# READ-ONLY role (AWS describe calls + Kubernetes view access, plus read on
# Flux's kinds via RBAC - eks-prod eks/rbac/flux_view). Fails the stage - and
# so the pipeline, which alerts - if the platform isn't actually usable,
# even though `eks-lifecycle up` itself succeeded.
#
# The in-cluster checks are re-evaluated until they all pass or a deadline
# expires, not checked once: right after `up` the cluster is still settling
# (Karpenter replaces or consolidates nodes, and DaemonSet pods bound to a
# node that is going away sit Pending until it's gone). A one-shot check
# failed on exactly that on 2026-12-07 and passed on retry. Only a cluster
# that is still not ready at the deadline fails.
set -euo pipefail

CLUSTER="${CLUSTER_NAME:?CLUSTER_NAME must be set}"
REGION="${AWS_REGION:?AWS_REGION must be set}"
EXPECTED_PVCS="${EXPECTED_BOUND_PVCS:-5}"
TIMEOUT="${VERIFY_TIMEOUT_SECONDS:-600}"
POLL="${VERIFY_POLL_SECONDS:-15}"

# One-shot AWS checks: these don't settle, so waiting wouldn't help.
fail=0
check() { if "$@"; then echo "PASS: $DESC"; else echo "FAIL: $DESC"; fail=1; fi; }

status=$(aws eks describe-cluster --name "$CLUSTER" --region "$REGION" --query cluster.status --output text)
DESC="cluster $CLUSTER is ACTIVE (got $status)"; check test "$status" = "ACTIVE"

# Nodes: the read-only role's EKS access policy (AmazonEKSViewPolicy) is
# namespaced and can't list cluster-scoped Nodes - and the policy that can
# (AmazonEKSAdminViewPolicy) can also read Secrets, so it isn't used.
# Instead: EC2 says the cluster has running instances, and every DaemonSet
# being fully ready (checked below) shows the nodes are Ready and schedulable.
instances=$(aws ec2 describe-instances --region "$REGION" \
  --filters Name=instance-state-name,Values=running "Name=tag:eks:cluster-name,Values=$CLUSTER" \
  --query 'length(Reservations[].Instances[])' --output text)
DESC="cluster has running EC2 instances ($instances)"; check test "$instances" -ge 1

[ "$fail" -eq 0 ] || exit 1

aws eks update-kubeconfig --name "$CLUSTER" --region "$REGION" >/dev/null

# Evaluates every in-cluster check once; prints PASS/FAIL lines and returns
# non-zero if any failed.
cluster_checks() {
  fail=0

  # Persistent data re-attached: every PVC bound, and the stateful ones bound
  # through the `ebs-static` class - which has no provisioner, so a Bound PVC
  # in it can only be bound to a static PV for a retained EBS volume, never a
  # fresh empty one. (PVC-only checks: the view access policy is namespaced.)
  local pvcs bound total persistent notready ks
  pvcs=$(kubectl get pvc -A -o json)
  bound=$(echo "$pvcs" | jq '[.items[] | select(.status.phase=="Bound")] | length')
  total=$(echo "$pvcs" | jq '.items | length')
  DESC="all PVCs Bound ($bound/$total)"; check test "$bound" -eq "$total"
  persistent=$(echo "$pvcs" | jq '[.items[] | select(.status.phase=="Bound" and .spec.storageClassName=="ebs-static")] | length')
  DESC="persistent volumes re-bound via ebs-static ($persistent, expected $EXPECTED_PVCS)"; check test "$persistent" -eq "$EXPECTED_PVCS"

  # Every Deployment/StatefulSet/DaemonSet fully available.
  notready=$(kubectl get deploy,statefulset -A -o json | jq -r '.items[] | select((.status.readyReplicas // 0) < (.spec.replicas // 0)) | "\(.kind)/\(.metadata.namespace)/\(.metadata.name)"')
  DESC="all Deployments/StatefulSets ready${notready:+ (not ready: $(echo $notready))}"; check test -z "$notready"
  notready=$(kubectl get daemonset -A -o json | jq -r '.items[] | select((.status.numberReady // 0) < (.status.desiredNumberScheduled // 0)) | "\(.metadata.namespace)/\(.metadata.name)"')
  DESC="all DaemonSets ready${notready:+ (not ready: $(echo $notready))}"; check test -z "$notready"

  # GitOps converged: every Flux Kustomization Ready (the apps stage waited
  # for this; checked again here so Verify reports it). A read error - e.g.
  # the role lost its Flux RBAC - is a failure, never a silent pass.
  if ks=$(kubectl get kustomizations.kustomize.toolkit.fluxcd.io -A -o json 2>&1); then
    notready=$(echo "$ks" | jq -r '.items[] | select(([.status.conditions[]? | select(.type=="Ready" and .status=="True")] | length) == 0) | "\(.metadata.namespace)/\(.metadata.name)"')
    total=$(echo "$ks" | jq '.items | length')
    DESC="Flux Kustomizations Ready ($total found${notready:+; not ready: $(echo $notready)})"; check test "$total" -ge 1 -a -z "$notready"
  else
    DESC="Flux Kustomizations readable ($(echo "$ks" | head -1))"; check false
  fi

  return "$fail"
}

deadline=$(( $(date +%s) + TIMEOUT ))
while true; do
  if out=$(cluster_checks); then
    echo "$out"
    exit 0
  fi
  if [ "$(date +%s)" -ge "$deadline" ]; then
    echo "$out"
    echo "cluster did not settle within ${TIMEOUT}s" >&2
    exit 1
  fi
  echo "waiting (${POLL}s): $(echo "$out" | grep '^FAIL' | sed 's/^FAIL: //' | paste -sd ';' -)"
  sleep "$POLL"
done
