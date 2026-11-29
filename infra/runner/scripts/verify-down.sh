#!/usr/bin/env bash
# Post-`down` verification, run by the down pipeline's Verify stage with a
# READ-ONLY role. Proves the teardown removed what costs money and kept
# what holds data - a "down: complete" exit code alone doesn't prove either.
set -euo pipefail

CLUSTER="${CLUSTER_NAME:?CLUSTER_NAME must be set}"
REGION="${AWS_REGION:?AWS_REGION must be set}"
EXPECTED_VOLUMES="${EXPECTED_PERSISTENT_VOLUMES:-5}"
fail=0
check() { if "$@"; then echo "PASS: $DESC"; else echo "FAIL: $DESC"; fail=1; fi; }

clusters=$(aws eks list-clusters --region "$REGION" --query "clusters[?@=='$CLUSTER'] | length(@)" --output text)
DESC="EKS cluster $CLUSTER is gone"; check test "$clusters" -eq 0

nat=$(aws ec2 describe-nat-gateways --region "$REGION" --filter Name=state,Values=pending,available \
  --query 'length(NatGateways)' --output text)
DESC="no NAT gateways left ($nat)"; check test "$nat" -eq 0

nodes=$(aws ec2 describe-instances --region "$REGION" \
  --filters Name=instance-state-name,Values=pending,running,stopping,stopped \
            "Name=tag:eks:cluster-name,Values=$CLUSTER" \
  --query 'length(Reservations[].Instances[])' --output text)
karp=$(aws ec2 describe-instances --region "$REGION" \
  --filters Name=instance-state-name,Values=pending,running,stopping,stopped \
            "Name=tag:karpenter.sh/managed-by,Values=$CLUSTER" \
  --query 'length(Reservations[].Instances[])' --output text)
DESC="no cluster EC2 instances left (node group: $nodes, Karpenter: $karp)"; check test "$nodes" -eq 0 -a "$karp" -eq 0

# The data must still be there: every persistent volume present and
# detached ("available"), none deleted.
vols=$(aws ec2 describe-volumes --region "$REGION" --filters Name=tag:persistent,Values=true \
  --query 'Volumes[].[Tags[?Key==`Name`]|[0].Value,State]' --output text)
echo "$vols"
present=$(echo "$vols" | grep -c . || true)
available=$(echo "$vols" | grep -c 'available$' || true)
DESC="persistent data volumes retained ($present present, $available available; expected $EXPECTED_VOLUMES)"
check test "$present" -eq "$EXPECTED_VOLUMES" -a "$available" -eq "$EXPECTED_VOLUMES"

exit "$fail"
