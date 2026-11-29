package main

import (
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func TestResourceTypeGone(t *testing.T) {
	gone := &runx.ExitError{Result: runx.Result{ExitCode: 1, Stderr: `error: resource mapping not found for name: "eks-prod-default" namespace: "" from "manifests/karpenter/nodepool.yaml": no matches for kind "NodePool" in version "karpenter.sh/v1"
ensure CRDs are installed first
error: resource mapping not found for name: "eks-prod-default" namespace: "" from "manifests/karpenter/ec2nodeclass.yaml": no matches for kind "EC2NodeClass" in version "karpenter.k8s.aws/v1"`}}
	if !resourceTypeGone(gone) {
		t.Error("missing CRD types should count as already deleted")
	}
	mixed := &runx.ExitError{Result: runx.Result{ExitCode: 1, Stderr: "error: resource mapping not found for name: x\nerror: Unauthorized"}}
	if resourceTypeGone(mixed) {
		t.Error("a real error mixed in must still fail")
	}
}
