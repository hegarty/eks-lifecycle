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

// TestFreeReleasedPersistentVolumes_OnlyReleasedWithDeadClaim: a Released PV
// (its PVC deleted by a partial down) loses the dead claim's uid so the same
// named claim can bind again; Bound and Available PVs are not touched.
func TestFreeReleasedPersistentVolumes_OnlyReleasedWithDeadClaim(t *testing.T) {
	r := runx.NewFakeRunner()
	r.ExpectExact("kubectl", []string{"get", "pv", "-l", "eks-prod/persistent=true", "-o", "json"}, runx.Result{Stdout: `{"items":[
	  {"metadata":{"name":"loki-storage-0"},"spec":{"claimRef":{"namespace":"observability","name":"storage-loki-0","uid":"dead"}},"status":{"phase":"Released"}},
	  {"metadata":{"name":"prometheus-db-0"},"spec":{"claimRef":{"namespace":"observability","name":"db","uid":"live"}},"status":{"phase":"Bound"}},
	  {"metadata":{"name":"tempo-storage-0"},"spec":{"claimRef":{"namespace":"observability","name":"storage-tempo-0"}},"status":{"phase":"Available"}}
	]}`}, nil)
	r.ExpectExact("kubectl", []string{"patch", "pv", "loki-storage-0", "--type", "merge", "-p", `{"spec":{"claimRef":{"uid":null,"resourceVersion":null}}}`}, runx.Result{}, nil)

	freed, err := FreeReleasedPersistentVolumes(context.Background(), r, "eks-prod/persistent=true")
	if err != nil {
		t.Fatalf("FreeReleasedPersistentVolumes: %v", err)
	}
	if len(freed) != 1 || freed[0] != "loki-storage-0" || len(r.Calls()) != 2 {
		t.Errorf("only loki-storage-0 should be patched: freed %v, %d calls", freed, len(r.Calls()))
	}
}

// TestRestartPodsMissingPodIdentity_OnlyOwnedPodsWithoutCredentials: a pod
// started while its association was missing is deleted so its controller
// recreates it with credentials; pods with credentials, other service
// accounts, bare pods and finished pods are left alone.
func TestRestartPodsMissingPodIdentity_OnlyOwnedPodsWithoutCredentials(t *testing.T) {
	owner := `"ownerReferences":[{"kind":"ReplicaSet","name":"kc"}]`
	r := runx.NewFakeRunner()
	r.ExpectExact("kubectl", []string{"get", "pods", "-n", "keycloak", "-o", "json"}, runx.Result{Stdout: `{"items":[
	  {"metadata":{"name":"no-creds",` + owner + `},"spec":{"serviceAccountName":"keycloak","containers":[{"env":[{"name":"KC_DB"}]}]},"status":{"phase":"Running"}},
	  {"metadata":{"name":"has-creds",` + owner + `},"spec":{"serviceAccountName":"keycloak","containers":[{"env":[{"name":"AWS_CONTAINER_CREDENTIALS_FULL_URI"}]}]},"status":{"phase":"Running"}},
	  {"metadata":{"name":"other-sa",` + owner + `},"spec":{"serviceAccountName":"default","containers":[{}]},"status":{"phase":"Running"}},
	  {"metadata":{"name":"bare"},"spec":{"serviceAccountName":"keycloak","containers":[{}]},"status":{"phase":"Running"}},
	  {"metadata":{"name":"done",` + owner + `},"spec":{"serviceAccountName":"keycloak","containers":[{}]},"status":{"phase":"Failed"}}
	]}`}, nil)
	r.ExpectExact("kubectl", []string{"delete", "pod", "no-creds", "-n", "keycloak", "--ignore-not-found", "--wait=false"}, runx.Result{}, nil)

	deleted, err := RestartPodsMissingPodIdentity(context.Background(), r, "keycloak", "keycloak")
	if err != nil {
		t.Fatalf("RestartPodsMissingPodIdentity: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != "keycloak/no-creds" || len(r.Calls()) != 2 {
		t.Errorf("only keycloak/no-creds should be deleted: %v, %d calls", deleted, len(r.Calls()))
	}
}
