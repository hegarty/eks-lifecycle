package main

import (
	"context"
	"fmt"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/awscli"
	"github.com/hegarty/eks-lifecycle/internal/k8s"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

// pollUntil is this program's one bounded-polling primitive — every
// readiness/cleanup wait below is built on it, never a fixed sleep.
func pollUntil(ctx context.Context, timeout, interval time.Duration, check func(context.Context) (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := check(ctx)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// waitClusterActive polls `aws eks describe-cluster` until the control
// plane reports ACTIVE, then points kubectl at it — the first readiness gate
// after applying the cluster unit.
func waitClusterActive(ctx context.Context, runner runx.Runner, profile, region, clusterName string, timeout time.Duration) error {
	if err := pollUntil(ctx, timeout, 15*time.Second, func(ctx context.Context) (bool, error) {
		status, err := awscli.DescribeCluster(ctx, runner, profile, region, clusterName)
		if err != nil {
			return false, nil // the cluster may not be describable for a few seconds right after creation; keep waiting
		}
		return status.Status == "ACTIVE", nil
	}); err != nil {
		return fmt.Errorf("waiting for cluster %s to become ACTIVE: %w", clusterName, err)
	}
	return awscli.UpdateKubeconfig(ctx, runner, profile, region, clusterName)
}

// waitNodesReady polls `kubectl get nodes` until at least minReady nodes
// report Ready — the gate after applying the system node group, before any
// Helm addon (which needs a schedulable node) is attempted.
func waitNodesReady(ctx context.Context, runner runx.Runner, minReady int, timeout time.Duration) error {
	return pollUntil(ctx, timeout, 10*time.Second, func(ctx context.Context) (bool, error) {
		counts, err := k8s.GetNodesReady(ctx, runner)
		if err != nil {
			return false, nil // API server may not be reachable yet immediately after cluster ACTIVE
		}
		return counts.Ready >= minReady, nil
	})
}

// waitKarpenterNodesTerminated polls EC2 for instances Karpenter launched
// until none remain — run after deleting the Karpenter NodePool/EC2NodeClass
// manifests during teardown, before destroying the Karpenter IAM/SQS unit or
// the cluster itself, so no EC2 instance is ever orphaned outside both
// Karpenter's and Terraform's control.
func waitKarpenterNodesTerminated(ctx context.Context, runner runx.Runner, profile, region, clusterName string, timeout time.Duration) error {
	return pollUntil(ctx, timeout, 15*time.Second, func(ctx context.Context) (bool, error) {
		ids, err := awscli.InstancesWithTag(ctx, runner, profile, region, "karpenter.sh/managed-by", clusterName)
		if err != nil {
			return false, err
		}
		return len(ids) == 0, nil
	})
}

// waitLoadBalancersGone polls for Kubernetes Services of type LoadBalancer
// to reach zero — teardown must not destroy the VPC/security groups out
// from under an NLB/ALB a controller is still deleting.
func waitLoadBalancersGone(ctx context.Context, runner runx.Runner, timeout time.Duration) error {
	return pollUntil(ctx, timeout, 15*time.Second, func(ctx context.Context) (bool, error) {
		n, err := k8s.LoadBalancerServiceCount(ctx, runner)
		if err != nil {
			return false, nil // kubectl may already be unreachable if apps were already torn down
		}
		return n == 0, nil
	})
}
