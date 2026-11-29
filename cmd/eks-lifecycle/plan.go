package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func cmdPlan(ctx context.Context, args []string) (int, error) {
	if len(args) < 1 || (args[0] != "up" && args[0] != "down") {
		return exitUsage, fmt.Errorf("usage: eks-lifecycle plan up|down [flags]")
	}
	direction := args[0]

	var c common
	fs := flag.NewFlagSet("plan "+direction, flag.ContinueOnError)
	addCommonFlags(fs, &c)
	out := fs.String("out", "", "directory to write saved plan files into (default: a fresh temp dir)")
	includeRetained := fs.Bool("include-retained", false, "down only: include retained/foundation units in the plan")
	if err := fs.Parse(args[1:]); err != nil {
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
	g, _, err := buildGraph(ctx, runner, cfg)
	if err != nil {
		return exitGenericFailure, err
	}

	planDir := *out
	if planDir == "" {
		planDir, err = newPlanDir()
		if err != nil {
			return exitGenericFailure, err
		}
	} else if err := os.MkdirAll(planDir, 0o755); err != nil {
		return exitGenericFailure, fmt.Errorf("creating %s: %w", planDir, err)
	}

	m, err := generatePlan(ctx, cfg, runner, g, direction, *includeRetained, planDir)
	if err != nil {
		return exitGenericFailure, err
	}

	changed := 0
	for _, u := range m.Units {
		marker := " "
		if u.HasChanges {
			marker = "*"
			changed++
		}
		fmt.Printf("%s %-55s changes=%v\n", marker, u.ID, u.HasChanges)
	}
	fmt.Printf("\n%d unit(s) planned, %d with changes.\n", len(m.Units), changed)
	fmt.Printf("Saved plan: %s\n", planDir)
	fmt.Printf("Apply with: eks-lifecycle %s --plan %s\n", direction, planDir)
	return exitOK, nil
}

func validateExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
