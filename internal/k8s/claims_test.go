package k8s

import (
	"context"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func TestReleasePersistentClaims_DeletesEachClaimRef(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("kubectl", []string{"get", "pv", "-l", "eks-prod/persistent=true", "-o", "json"}, runx.Result{Stdout: `{"items":[
	  {"spec":{"claimRef":{"namespace":"redpanda","name":"datadir-redpanda-0"}}},
	  {"spec":{"claimRef":{"namespace":"observability","name":"storage-loki-0"}}},
	  {"spec":{}}
	]}`}, nil)
	r.ExpectExact("kubectl", []string{"delete", "pvc", "datadir-redpanda-0", "-n", "redpanda", "--ignore-not-found", "--wait=true", "--timeout=5m"}, runx.Result{}, nil)
	r.ExpectExact("kubectl", []string{"delete", "pvc", "storage-loki-0", "-n", "observability", "--ignore-not-found", "--wait=true", "--timeout=5m"}, runx.Result{}, nil)

	if err := ReleasePersistentClaims(context.Background(), r, "eks-prod/persistent=true"); err != nil {
		t.Fatalf("ReleasePersistentClaims: %v", err)
	}
	if n := len(r.Calls()); n != 3 {
		t.Errorf("expected 1 get + 2 deletes (PV without claimRef skipped), got %d calls", n)
	}
}
