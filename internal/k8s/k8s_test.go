package k8s

import (
	"context"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func TestGetNodesReady_CountsReadyConditionOnly(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("kubectl", []string{"get", "nodes", "-o", "json"}, runx.Result{Stdout: `{
		"items": [
			{"status": {"conditions": [{"type": "Ready", "status": "True"}]}},
			{"status": {"conditions": [{"type": "Ready", "status": "False"}]}},
			{"status": {"conditions": [{"type": "MemoryPressure", "status": "False"}, {"type": "Ready", "status": "True"}]}}
		]
	}`}, nil)

	counts, err := GetNodesReady(context.Background(), r)
	if err != nil {
		t.Fatalf("GetNodesReady: %v", err)
	}
	if counts.Total != 3 || counts.Ready != 2 {
		t.Errorf("expected 2/3 ready, got %d/%d", counts.Ready, counts.Total)
	}
}

func TestLoadBalancerServiceCount(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("kubectl", []string{"get", "svc", "-A", "-o", "json"}, runx.Result{Stdout: `{
		"items": [
			{"spec": {"type": "ClusterIP"}},
			{"spec": {"type": "LoadBalancer"}},
			{"spec": {"type": "LoadBalancer"}}
		]
	}`}, nil)

	n, err := LoadBalancerServiceCount(context.Background(), r)
	if err != nil {
		t.Fatalf("LoadBalancerServiceCount: %v", err)
	}
	if n != 2 {
		t.Errorf("expected 2 LoadBalancer services, got %d", n)
	}
}
