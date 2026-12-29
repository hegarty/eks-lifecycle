// Package k8s wraps the installed `kubectl`/`helm` binaries for readiness
// polling and the one non-Terragrunt manifest step (Karpenter's
// NodePool/EC2NodeClass). It assumes a kubeconfig context already points at
// the target cluster — this program never manages kubeconfig itself.
package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

// NodeCounts is the result of a `kubectl get nodes` readiness check.
type NodeCounts struct {
	Ready int
	Total int
}

func GetNodesReady(ctx context.Context, r runx.Runner) (NodeCounts, error) {
	res, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"get", "nodes", "-o", "json"}})
	if err != nil {
		return NodeCounts{}, fmt.Errorf("kubectl get nodes: %w", err)
	}
	var list struct {
		Items []struct {
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
		return NodeCounts{}, fmt.Errorf("parsing kubectl get nodes output: %w", err)
	}
	counts := NodeCounts{Total: len(list.Items)}
	for _, n := range list.Items {
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				counts.Ready++
			}
		}
	}
	return counts, nil
}

// RolloutStatus runs `kubectl rollout status <kind>/<name> -n <namespace>
// --timeout=<timeout>` — used as the addon/app readiness check: it blocks
// (bounded by --timeout) until the rollout is actually done, rather than a
// fixed sleep.
func RolloutStatus(ctx context.Context, r runx.Runner, kind, name, namespace, timeout string) error {
	args := []string{"rollout", "status", kind + "/" + name, "--timeout=" + timeout}
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	if _, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: args, Stream: true}); err != nil {
		return fmt.Errorf("kubectl rollout status %s/%s: %w", kind, name, err)
	}
	return nil
}

type HelmRelease struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Status    string `json:"status"`
	Chart     string `json:"chart"`
}

// HelmList runs `helm list -A -o json`.
func HelmList(ctx context.Context, r runx.Runner) ([]HelmRelease, error) {
	res, err := r.Run(ctx, runx.Cmd{Name: "helm", Args: []string{"list", "-A", "-o", "json"}})
	if err != nil {
		return nil, fmt.Errorf("helm list: %w", err)
	}
	var out []HelmRelease
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return nil, fmt.Errorf("parsing helm list output: %w", err)
	}
	return out, nil
}

// Apply runs `kubectl apply -f <path>` (the Karpenter manifest step).
func Apply(ctx context.Context, r runx.Runner, path string) error {
	if _, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"apply", "-f", path}, Stream: true}); err != nil {
		return fmt.Errorf("kubectl apply -f %s: %w", path, err)
	}
	return nil
}

// Delete runs `kubectl delete -f <path> --ignore-not-found`.
func Delete(ctx context.Context, r runx.Runner, path string) error {
	if _, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"delete", "-f", path, "--ignore-not-found"}, Stream: true}); err != nil {
		return fmt.Errorf("kubectl delete -f %s: %w", path, err)
	}
	return nil
}

// LoadBalancerServiceCount runs `kubectl get svc -A -o json` and counts
// Services of type LoadBalancer still holding a cloud resource — used during
// teardown to wait for Kubernetes-controller-created NLBs/ALBs to actually
// finish deleting before destroying the VPC/security groups beneath them.
func LoadBalancerServiceCount(ctx context.Context, r runx.Runner) (int, error) {
	res, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"get", "svc", "-A", "-o", "json"}})
	if err != nil {
		return 0, fmt.Errorf("kubectl get svc -A: %w", err)
	}
	var list struct {
		Items []struct {
			Spec struct {
				Type string `json:"type"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
		return 0, fmt.Errorf("parsing kubectl get svc output: %w", err)
	}
	count := 0
	for _, s := range list.Items {
		if strings.EqualFold(s.Spec.Type, "LoadBalancer") {
			count++
		}
	}
	return count, nil
}

// ClaimRef identifies the PVC a PersistentVolume is bound or reserved to.
type ClaimRef struct {
	Namespace string
	Name      string
}

// ClaimsForPVs lists the claimRefs of every PersistentVolume matching
// selector (a label selector).
func ClaimsForPVs(ctx context.Context, r runx.Runner, selector string) ([]ClaimRef, error) {
	res, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"get", "pv", "-l", selector, "-o", "json"}})
	if err != nil {
		return nil, fmt.Errorf("kubectl get pv -l %s: %w", selector, err)
	}
	var list struct {
		Items []struct {
			Spec struct {
				ClaimRef *struct {
					Namespace string `json:"namespace"`
					Name      string `json:"name"`
				} `json:"claimRef"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
		return nil, fmt.Errorf("parsing kubectl get pv output: %w", err)
	}
	var out []ClaimRef
	for _, pv := range list.Items {
		if pv.Spec.ClaimRef != nil && pv.Spec.ClaimRef.Name != "" {
			out = append(out, ClaimRef{Namespace: pv.Spec.ClaimRef.Namespace, Name: pv.Spec.ClaimRef.Name})
		}
	}
	return out, nil
}

// ReleasePersistentClaims deletes every PVC bound/reserved to a PV matching
// selector, waiting (bounded) for each to be gone. Used before tearing down
// the unit that owns those PVs: the kubernetes.io/pv-protection finalizer
// blocks deleting a PV while its PVC exists, and StatefulSet PVCs survive
// `helm uninstall` - without this, the PV destroy hangs until it times out
// (seen on the second eks-prod teardown, 2026-11-28). The PVs are Retain,
// so deleting a PVC never touches the underlying volume's data.
func ReleasePersistentClaims(ctx context.Context, r runx.Runner, selector string) error {
	claims, err := ClaimsForPVs(ctx, r, selector)
	if err != nil {
		return err
	}
	for _, c := range claims {
		args := []string{"delete", "pvc", c.Name, "-n", c.Namespace, "--ignore-not-found", "--wait=true", "--timeout=5m"}
		if _, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: args, Stream: true, Prefix: "release-pvc"}); err != nil {
			return fmt.Errorf("deleting PVC %s/%s: %w", c.Namespace, c.Name, err)
		}
	}
	return nil
}

// FreeReleasedPersistentVolumes makes every Released PV matching selector
// bindable again by dropping the dead claim's uid and resourceVersion from
// its claimRef; the claim's namespace and name stay, so only the intended
// PVC can bind. A PV is left Released when its PVC was deleted but the PV
// itself survived - e.g. a `down` that released the claims and then stopped
// before destroying the PV unit (2026-12-29: Loki and Grafana then hung
// Pending until Helm's atomic install timed out). The PVs are Retain; the
// volume and its data are untouched. Returns the PVs it freed.
func FreeReleasedPersistentVolumes(ctx context.Context, r runx.Runner, selector string) ([]string, error) {
	res, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"get", "pv", "-l", selector, "-o", "json"}})
	if err != nil {
		return nil, fmt.Errorf("kubectl get pv -l %s: %w", selector, err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				ClaimRef *struct {
					UID string `json:"uid"`
				} `json:"claimRef"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
		return nil, fmt.Errorf("parsing kubectl get pv output: %w", err)
	}
	var freed []string
	for _, pv := range list.Items {
		if pv.Status.Phase != "Released" || pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.UID == "" {
			continue
		}
		args := []string{"patch", "pv", pv.Metadata.Name, "--type", "merge", "-p", `{"spec":{"claimRef":{"uid":null,"resourceVersion":null}}}`}
		if _, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: args}); err != nil {
			return freed, fmt.Errorf("freeing PV %s: %w", pv.Metadata.Name, err)
		}
		freed = append(freed, pv.Metadata.Name)
	}
	return freed, nil
}

// PodIdentityEnv is the variable EKS Pod Identity injects into every
// container of a pod whose service account has an association.
const PodIdentityEnv = "AWS_CONTAINER_CREDENTIALS_FULL_URI"

// RestartPodsMissingPodIdentity deletes controller-owned pods that run as
// serviceAccount in namespace but have no Pod Identity credentials. Pod
// Identity injects credentials only when a pod is created, so a pod created
// while its association was missing (e.g. recreated during a partial
// `down` that destroyed the association) never gets them and fails reading
// its secrets until it is replaced. Its controller (Deployment, StatefulSet,
// Job) recreates it with credentials. Pods without an owner are left alone.
// Returns the pods it deleted.
func RestartPodsMissingPodIdentity(ctx context.Context, r runx.Runner, namespace, serviceAccount string) ([]string, error) {
	res, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: []string{"get", "pods", "-n", namespace, "-o", "json"}})
	if err != nil {
		return nil, fmt.Errorf("kubectl get pods -n %s: %w", namespace, err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name            string            `json:"name"`
				OwnerReferences []json.RawMessage `json:"ownerReferences"`
				DeletionTS      *string           `json:"deletionTimestamp"`
			} `json:"metadata"`
			Spec struct {
				ServiceAccountName string `json:"serviceAccountName"`
				Containers         []struct {
					Env []struct {
						Name string `json:"name"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
		return nil, fmt.Errorf("parsing kubectl get pods output: %w", err)
	}
	var deleted []string
	for _, p := range list.Items {
		if p.Spec.ServiceAccountName != serviceAccount || len(p.Metadata.OwnerReferences) == 0 || p.Metadata.DeletionTS != nil ||
			p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
			continue
		}
		has := false
		for _, c := range p.Spec.Containers {
			for _, e := range c.Env {
				if e.Name == PodIdentityEnv {
					has = true
				}
			}
		}
		if has {
			continue
		}
		args := []string{"delete", "pod", p.Metadata.Name, "-n", namespace, "--ignore-not-found", "--wait=false"}
		if _, err := r.Run(ctx, runx.Cmd{Name: "kubectl", Args: args}); err != nil {
			return deleted, fmt.Errorf("deleting pod %s/%s: %w", namespace, p.Metadata.Name, err)
		}
		deleted = append(deleted, namespace+"/"+p.Metadata.Name)
	}
	return deleted, nil
}
