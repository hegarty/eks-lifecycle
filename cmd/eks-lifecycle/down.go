package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/awscli"
	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/k8s"
	"github.com/hegarty/eks-lifecycle/internal/orchestrator"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func cmdDown(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	planDirFlag := fs.String("plan", "", "apply a previously saved teardown plan directory (from `plan down`)")
	includeRetained := fs.Bool("include-retained", false, "also destroy retained/foundation units (RDS, S3, VPC, ECR, budgets) — Terraform-side safeguards like RDS deletion_protection still apply and are never toggled by this tool. Secrets Manager units are never destroyed, even with this flag")
	nonInteractive := fs.Bool("non-interactive", false, "do not prompt interactively; requires --confirm (the future-automation path)")
	confirmToken := fs.String("confirm", "", "with --non-interactive, must exactly match lifecycle.yaml's confirmation.destroy_phrase")
	dryRun := fs.Bool("dry-run", false, "preview only; never destroys anything")
	if err := fs.Parse(args); err != nil {
		return exitUsage, err
	}

	cfg, err := c.loadConfig()
	if err != nil {
		return exitGenericFailure, err
	}
	if errs := cfg.Validate(validateExists); len(errs) > 0 {
		return exitGenericFailure, fmt.Errorf("lifecycle.yaml is invalid: %v", errs)
	}

	runner := runx.ExecRunner{}
	g, appList, err := buildGraph(ctx, runner, cfg)
	if err != nil {
		return exitGenericFailure, err
	}
	order := g.DownOrder(*includeRetained)

	confirmed, code, err := gateDownConfirmation(cfg, order, *dryRun, *nonInteractive, *confirmToken)
	if err != nil {
		return code, err
	}

	var planDir string
	var preplanned map[string]plannedUnit
	if *planDirFlag != "" {
		m, err := loadPlanManifest(ctx, runner, *planDirFlag, cfg.Infra.RepoPath, "down")
		if err != nil {
			return exitGenericFailure, err
		}
		planDir = *planDirFlag
		preplanned = m.byUnit()
	} else {
		planDir, err = newPlanDir()
		if err != nil {
			return exitGenericFailure, err
		}
		defer os.RemoveAll(planDir)
	}

	eng := buildEngine(cfg, g, appList, runner, c.profile, planDir, preplanned, c.logger())

	// Point kubectl at the cluster ourselves: a fresh runner (CodeBuild) has
	// no kubeconfig, and the kubectl-based steps (Karpenter manifest delete,
	// PVC release) would otherwise talk to localhost. If the cluster is
	// already gone, there is nothing left for those steps to delete.
	if !*dryRun {
		clusterUp, err := prepareClusterAccess(ctx, runner, cfg, c.profile)
		if err != nil {
			return exitGenericFailure, err
		}
		if !clusterUp {
			c.logger().Warn("cluster is not ACTIVE (absent or deleting): skipping kubectl-based teardown steps; the Karpenter EC2 termination check still runs", "cluster", cfg.Infra.ClusterName)
			eng.PreDeleteHooks = nil
			eng.Manifests = skipManifestDeletes{inner: eng.Manifests}
			// The Karpenter post-step's LoadBalancer-Service wait needs kubectl:
			// with no cluster it can only time out (a re-run of an interrupted
			// down failed exactly so, 2026-12-14). Keep its EC2 check.
			eng.PostDeleteHooks = buildPostDeleteHooks(cfg, runner, c.profile, false)
		}
	}

	if err := eng.Down(ctx, orchestrator.DownOptions{IncludeRetained: *includeRetained, DryRun: *dryRun, Confirmed: confirmed}); err != nil {
		return mapEngineErr(ctx, err)
	}

	if *dryRun {
		fmt.Println("down --dry-run: complete, nothing was changed")
	} else {
		fmt.Println("down: complete")
	}
	return exitOK, nil
}

// gateDownConfirmation implements the two supported confirmation paths:
// interactive (type the configured phrase) by default, or
// --non-interactive --confirm=PHRASE for future unattended automation.
// --dry-run never mutates anything, so it's treated as pre-confirmed —
// there's nothing destructive to gate.
func gateDownConfirmation(cfg *config.Config, order []string, dryRun, nonInteractive bool, confirmToken string) (bool, int, error) {
	if dryRun {
		return true, exitOK, nil
	}
	if nonInteractive {
		if confirmToken != cfg.Confirmation.DestroyPhrase {
			return false, exitConfirmationNeeded, errors.New("--non-interactive requires --confirm matching lifecycle.yaml's confirmation.destroy_phrase exactly")
		}
		return true, exitOK, nil
	}

	fmt.Println("About to tear down, in this order:")
	for _, id := range order {
		fmt.Println("  -", id)
	}
	fmt.Printf("\nType %q to confirm: ", cfg.Confirmation.DestroyPhrase)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != cfg.Confirmation.DestroyPhrase {
		return false, exitConfirmationNeeded, errors.New("aborted: confirmation phrase did not match")
	}
	return true, exitOK, nil
}

// buildPreDeleteHooks releases the PVCs bound to the retained EBS volumes'
// static PVs before the unit owning those PVs is torn down - see
// k8s.ReleasePersistentClaims for why that step otherwise hangs.
func buildPreDeleteHooks(cfg *config.Config, runner runx.Runner) map[string]func(context.Context) error {
	hooks := map[string]func(context.Context) error{}
	if cfg.Infra.PersistentVolumesUnit == "" || cfg.Infra.PersistentVolumeSelector == "" {
		return hooks
	}
	hooks[cfg.Infra.PersistentVolumesUnit] = func(ctx context.Context) error {
		return k8s.ReleasePersistentClaims(ctx, runner, cfg.Infra.PersistentVolumeSelector)
	}
	return hooks
}

// buildPostDeleteHooks: after the Karpenter manifest is deleted, wait for
// LoadBalancer Services to go (kubectl; only when clusterReachable) and for
// Karpenter's EC2 instances to terminate (AWS API; always).
func buildPostDeleteHooks(cfg *config.Config, runner runx.Runner, profile string, clusterReachable bool) map[string]func(context.Context) error {
	hooks := map[string]func(context.Context) error{}
	if cfg.Infra.KarpenterManifest == "" {
		return hooks
	}
	hooks[cfg.Infra.KarpenterManifest] = func(ctx context.Context) error {
		if clusterReachable {
			if err := waitLoadBalancersGone(ctx, runner, 5*time.Minute); err != nil {
				return fmt.Errorf("waiting for LoadBalancer services to finish cleaning up: %w", err)
			}
		}
		if cfg.Infra.ClusterName != "" {
			if err := waitKarpenterNodesTerminated(ctx, runner, profile, cfg.Infra.AWS.Region, cfg.Infra.ClusterName, 10*time.Minute); err != nil {
				return fmt.Errorf("waiting for Karpenter-managed EC2 instances to terminate: %w", err)
			}
		}
		return nil
	}
	return hooks
}

// prepareClusterAccess writes a kubeconfig entry for the cluster if it is
// ACTIVE and reports whether it is. "Not found" means already torn down
// (false, nil); any other lookup failure is returned - it must not be
// mistaken for "nothing to clean up".
func prepareClusterAccess(ctx context.Context, runner runx.Runner, cfg *config.Config, profile string) (bool, error) {
	if cfg.Infra.ClusterName == "" {
		return true, nil // no cluster wiring configured: leave kubectl as-is
	}
	st, err := awscli.DescribeCluster(ctx, runner, profile, cfg.Infra.AWS.Region, cfg.Infra.ClusterName)
	if err != nil {
		var exitErr *runx.ExitError
		if errors.As(err, &exitErr) && strings.Contains(exitErr.Result.Stderr, "ResourceNotFoundException") {
			return false, nil
		}
		return false, fmt.Errorf("checking cluster %s before teardown: %w", cfg.Infra.ClusterName, err)
	}
	if st.Status != "ACTIVE" {
		return false, nil
	}
	if err := awscli.UpdateKubeconfig(ctx, runner, profile, cfg.Infra.AWS.Region, cfg.Infra.ClusterName); err != nil {
		return false, err
	}
	return true, nil
}

// skipManifestDeletes is used when the cluster is already gone: there is
// nothing for `kubectl delete` to delete, and no API server to ask.
type skipManifestDeletes struct {
	inner orchestrator.ManifestExecutor
}

func (s skipManifestDeletes) Apply(ctx context.Context, id string) error {
	return s.inner.Apply(ctx, id)
}
func (s skipManifestDeletes) Delete(context.Context, string) error { return nil }
