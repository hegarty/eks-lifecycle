#!/usr/bin/env bash
# Post-`up` verification, run by the up pipeline's Verify stage with a
# READ-ONLY role (AWS describe calls + Kubernetes view access). Fails the
# stage - and so the pipeline, which alerts - if the platform isn't
# actually usable, even though `eks-lifecycle up` itself succeeded.
set -euo pipefail

CLUSTER="${CLUSTER_NAME:?CLUSTER_NAME must be set}"
REGION="${AWS_REGION:?AWS_REGION must be set}"
EXPECTED_PVCS="${EXPECTED_BOUND_PVCS:-5}"
fail=0
check() { if "$@"; then echo "PASS: $DESC"; else echo "FAIL: $DESC"; fail=1; fi; }

status=$(aws eks describe-cluster --name "$CLUSTER" --region "$REGION" --query cluster.status --output text)
DESC="cluster $CLUSTER is ACTIVE (got $status)"; check test "$status" = "ACTIVE"

aws eks update-kubeconfig --name "$CLUSTER" --region "$REGION" >/dev/null

ready=$(kubectl get nodes -o json | jq '[.items[] | select(any(.status.conditions[]; .type=="Ready" and .status=="True"))] | length')
DESC="at least one node Ready (got $ready)"; check test "$ready" -ge 1

# Persistent data re-attached: every PVC bound, and the stateful ones bound
# through the `ebs-static` class - which has no provisioner, so a Bound PVC
# in it can only be bound to a static PV for a retained EBS volume, never a
# fresh empty one. (PVC-only checks: the view access policy is namespaced.)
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

exit "$fail"
