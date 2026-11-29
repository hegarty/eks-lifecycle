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

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/orchestrator"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func cmdUp(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	planDirFlag := fs.String("plan", "", "apply a previously saved plan directory (from `plan up`) instead of planning fresh")
	yes := fs.Bool("yes", false, "skip the interactive confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "preview only; plans but never applies, deploys, or mutates anything")
	only := fs.String("only", "", "run only this single node ID (debugging aid)")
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

	logger := c.logger()
	runner := runx.ExecRunner{}

	g, appList, err := buildGraph(ctx, runner, cfg)
	if err != nil {
		return exitGenericFailure, err
	}

	order := g.UpOrder()
	if *only != "" {
		order = []string{*only}
	}

	if !*dryRun && !*yes {
		fmt.Println("About to run `up` in this order:")
		for _, id := range order {
			fmt.Println("  -", id)
		}
		if !confirm("Proceed? [y/N] ") {
			return exitConfirmationNeeded, errors.New("aborted: confirmation declined")
		}
	}

	var planDir string
	var preplanned map[string]plannedUnit
	if *planDirFlag != "" {
		m, err := loadPlanManifest(ctx, runner, *planDirFlag, cfg.Infra.RepoPath, "up")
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

	eng := buildEngine(cfg, g, appList, runner, c.profile, planDir, preplanned, logger)

	if err := eng.Up(ctx, orchestrator.UpOptions{Only: *only, DryRun: *dryRun}); err != nil {
		return mapEngineErr(ctx, err)
	}

	if *dryRun {
		fmt.Println("up --dry-run: complete, nothing was changed")
	} else {
		fmt.Println("up: complete")
	}
	return exitOK, nil
}

func buildPostApplyHooks(cfg *config.Config, runner runx.Runner, profile string) map[string]func(context.Context) error {
	hooks := map[string]func(context.Context) error{}
	if cfg.Infra.ClusterUnit != "" && cfg.Infra.ClusterName != "" {
		hooks[cfg.Infra.ClusterUnit] = func(ctx context.Context) error {
			return waitClusterActive(ctx, runner, profile, cfg.Infra.AWS.Region, cfg.Infra.ClusterName, 20*time.Minute)
		}
	}
	if cfg.Infra.NodeGroupUnit != "" {
		hooks[cfg.Infra.NodeGroupUnit] = func(ctx context.Context) error {
			return waitNodesReady(ctx, runner, 1, 10*time.Minute)
		}
	}
	return hooks
}

func confirm(prompt string) bool {
	fmt.Print(prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.TrimSpace(strings.ToLower(line))
	return line == "y" || line == "yes"
}
