package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/awscli"
	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/history"
	"github.com/hegarty/eks-lifecycle/internal/k8s"
	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// cmdStatus is entirely read-only: it never runs `terragrunt init`/plan (so
// it works even when module tags/MODULE_SOURCE can't resolve), and tolerates
// an unreachable cluster or missing kubeconfig gracefully.
func cmdStatus(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	if err := fs.Parse(args); err != nil {
		return exitUsage, err
	}

	cfg, err := c.loadConfig()
	if err != nil {
		return exitGenericFailure, err
	}
	runner := runx.ExecRunner{}

	g, appList, err := buildGraph(ctx, runner, cfg)
	if err != nil {
		return exitGenericFailure, err
	}

	fmt.Println("== Terragrunt units (state-object existence, via S3 HeadObject — no `terragrunt init` required) ==")
	bucket := cfg.Infra.AWS.StateBucket()
	for _, id := range g.UpOrder() {
		n := g.Node(id)
		if n.Kind != tgraph.KindUnit {
			continue
		}
		exists, err := awscli.ObjectExists(ctx, runner, c.profile, bucket, config.StateKey(id))
		status := "no state (never applied)"
		if err != nil {
			status = fmt.Sprintf("unknown (%v)", err)
		} else if exists {
			status = "has state (applied at least once)"
		}
		retain := ""
		if n.Retain {
			retain = "  [retained]"
		}
		fmt.Printf("  %-55s %s%s\n", id, status, retain)
	}

	fmt.Println("\n== Cluster ==")
	if cfg.Infra.ClusterName == "" {
		fmt.Println("  infra.cluster_name not set in lifecycle.yaml — skipping")
	} else if cs, err := awscli.DescribeCluster(ctx, runner, c.profile, cfg.Infra.AWS.Region, cfg.Infra.ClusterName); err != nil {
		fmt.Printf("  unreachable: %v\n", err)
	} else {
		fmt.Printf("  %s: %s\n", cfg.Infra.ClusterName, cs.Status)
		if counts, err := k8s.GetNodesReady(ctx, runner); err == nil {
			fmt.Printf("  nodes: %d/%d Ready\n", counts.Ready, counts.Total)
		} else {
			fmt.Printf("  nodes: kubectl unreachable (%v) — run `aws eks update-kubeconfig`?\n", err)
		}
		if releases, err := k8s.HelmList(ctx, runner); err == nil {
			fmt.Printf("  helm releases: %d\n", len(releases))
			for _, r := range releases {
				fmt.Printf("    - %s/%s: %s\n", r.Namespace, r.Name, r.Status)
			}
		}
	}

	fmt.Println("\n== Applications ==")
	for _, a := range appList {
		state := "not deployable (no deploy command configured)"
		if a.Deployable() {
			state = "deployable"
		}
		fmt.Printf("  %-25s status=%-10s %s\n", a.Name, a.Status, state)
	}

	fmt.Println("\n== Lock ==")
	meta, held, err := lock.Peek(lockPath(cfg))
	if err != nil {
		fmt.Printf("  could not read lock state: %v\n", err)
	} else if meta.Operation == "" {
		fmt.Println("  not held")
	} else if held {
		fmt.Printf("  HELD by pid %d (%s) running %q since %s\n", meta.PID, meta.Hostname, meta.Operation, meta.StartedAt.Format(time.RFC3339))
	} else {
		fmt.Printf("  stale (pid %d no longer running) — will be reclaimed on next up/down\n", meta.PID)
	}

	fmt.Println("\n== Last recorded execution history (hint only — Terraform state above is authoritative) ==")
	recs, err := history.LastStatus(historyPath(cfg))
	if err != nil {
		fmt.Printf("  could not read history: %v\n", err)
	} else if len(recs) == 0 {
		fmt.Println("  (none)")
	} else {
		for id, r := range recs {
			fmt.Printf("  %-55s %s at %s\n", id, r.Status, r.Timestamp.Format(time.RFC3339))
		}
	}

	return exitOK, nil
}
