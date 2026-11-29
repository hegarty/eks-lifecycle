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
