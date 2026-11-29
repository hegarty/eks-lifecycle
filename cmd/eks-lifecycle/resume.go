package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/history"
	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/orchestrator"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// cmdResume reconciles actual state (via a real `terragrunt plan` per unit —
// Terraform state is authoritative, never the local history, and an S3
// state object merely *existing* proves nothing: a unit whose apply failed
// partway through still has a state object, just not the resources its
// config expects) and continues whichever operation was last recorded, from
// the first node whose plan still shows changes needed — not from wherever
// the local history file says it stopped.
func cmdResume(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	yes := fs.Bool("yes", false, "for a resumed `up`: skip the confirmation prompt")
	nonInteractive := fs.Bool("non-interactive", false, "for a resumed `down`: do not prompt; requires --confirm")
	confirmToken := fs.String("confirm", "", "for a resumed `down` with --non-interactive")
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

	meta, held, err := lock.Peek(lockPath(cfg))
	if err != nil {
		return exitGenericFailure, fmt.Errorf("reading lock state: %w", err)
	}
	if held {
		return exitLockHeld, fmt.Errorf("another run is still live (pid %d on %s running %q) — wait for it or investigate before resuming", meta.PID, meta.Hostname, meta.Operation)
	}

	direction := meta.Operation
	if direction == "" {
		recs, err := history.ReadAll(historyPath(cfg))
		if err != nil {
			return exitGenericFailure, fmt.Errorf("reading history: %w", err)
		}
		if len(recs) == 0 {
			return exitGenericFailure, errors.New("no lock or history found — nothing to resume; run `up` or `down` directly")
		}
		direction = recs[len(recs)-1].Operation
	}
	if direction != "up" && direction != "down" {
		return exitGenericFailure, fmt.Errorf("could not determine whether to resume up or down (saw operation %q)", direction)
	}

	scratchPlanDir, err := os.MkdirTemp("", "eks-lifecycle-resume-check-")
	if err != nil {
		return exitGenericFailure, fmt.Errorf("creating scratch plan dir for resume check: %w", err)
	}
	defer os.RemoveAll(scratchPlanDir)
	units := &terragruntUnitExecutor{repoPath: cfg.Infra.RepoPath, planDir: scratchPlanDir, runner: runner}

	from, err := determineResumePoint(ctx, units, cfg, g, direction)
	if err != nil {
		return exitGenericFailure, err
	}
	if from == "" {
		fmt.Printf("resume: every node already reflects %s's target state — nothing to do\n", direction)
		return exitOK, nil
	}
	fmt.Printf("resume: reconciled actual state against the last %s — resuming from %s\n", direction, from)

	logger := c.logger()

	if direction == "up" {
		if !*yes {
			if !confirm(fmt.Sprintf("Resume `up` from %s? [y/N] ", from)) {
				return exitConfirmationNeeded, errors.New("aborted: confirmation declined")
			}
		}
		planDir, err := newPlanDir()
		if err != nil {
			return exitGenericFailure, err
		}
		eng := buildEngine(cfg, g, appList, runner, c.profile, planDir, nil, logger)
		if err := eng.Up(ctx, orchestrator.UpOptions{From: from}); err != nil {
			return mapEngineErr(ctx, err)
		}
		fmt.Println("resume: complete")
		return exitOK, nil
	}

	order := g.DownOrder(false)
	remaining := applyFromDisplay(order, from)
	confirmed, code, err := gateDownConfirmation(cfg, remaining, false, *nonInteractive, *confirmToken)
	if err != nil {
		return code, err
	}
	planDir, err := newPlanDir()
	if err != nil {
		return exitGenericFailure, err
	}
	eng := buildEngine(cfg, g, appList, runner, c.profile, planDir, nil, logger)
	if err := eng.Down(ctx, orchestrator.DownOptions{From: from, Confirmed: confirmed}); err != nil {
		return mapEngineErr(ctx, err)
	}
	fmt.Println("resume: complete")
	return exitOK, nil
}

func mapEngineErr(ctx context.Context, err error) (int, error) {
	switch {
	case errors.Is(err, orchestrator.ErrAlreadyRunning):
		return exitLockHeld, err
	case errors.Is(err, orchestrator.ErrConfirmationRequired):
		return exitConfirmationNeeded, err
	case ctx.Err() != nil:
		return exitInterrupted, err
	default:
		return exitGenericFailure, err
	}
}

func applyFromDisplay(order []string, from string) []string {
	for i, id := range order {
		if id == from {
			return order[i:]
		}
	}
	return order
}

// determineResumePoint walks direction's order and returns the first node ID
// whose real, externally-verified state doesn't yet match that direction's
// target: for a Terragrunt unit, that means actually planning it (the same
// `terragrunt plan -detailed-exitcode` the engine itself uses during a
// normal up/down) and checking for a clean, no-changes result — not merely
// whether an S3 state object exists, which a unit acquires the moment any
// apply first touches it, succeeded or not. Manifest/application nodes have
// no Terraform state to plan against, so they fall back to the last
// recorded history status as a (clearly weaker, but it's all that exists)
// signal.
func determineResumePoint(ctx context.Context, units orchestrator.UnitExecutor, cfg *config.Config, g *tgraph.Graph, direction string) (string, error) {
	var order []string
	if direction == "down" {
		order = g.DownOrder(false)
	} else {
		order = g.UpOrder()
	}

	lastStatus, err := history.LastStatus(historyPath(cfg))
	if err != nil {
		return "", fmt.Errorf("reading history: %w", err)
	}

	for _, id := range order {
		n := g.Node(id)
		if n.Kind == tgraph.KindUnit {
			outcome, err := units.Plan(ctx, id, direction == "down")
			if err != nil {
				return "", fmt.Errorf("checking state for %s: %w", id, err)
			}
			if outcome.HasChanges {
				return id, nil
			}
			continue
		}
		rec, ok := lastStatus[id]
		if !ok || (rec.Status != history.Succeeded && rec.Status != history.Skipped) {
			return id, nil
		}
	}
	return "", nil
}
