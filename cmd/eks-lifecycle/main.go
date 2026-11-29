// Command eks-lifecycle orchestrates the eks-prod Terragrunt repo's
// infrastructure lifecycle and, once they exist, its applications' deploys —
// run by hand from a laptop today, designed to be runnable unattended later.
//
// doctor/graph/status/plan are read-only. up/down are the only commands that
// mutate anything, and only by applying a plan this same invocation (or a
// prior `plan` run) generated and saved — never an unreviewed, freshly
// recomputed change.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) < 2 {
		usage()
		os.Exit(exitUsage)
	}

	var code int
	var err error

	switch os.Args[1] {
	case "up", "down", "resume":
		keepAwake()
	}

	switch os.Args[1] {
	case "doctor":
		code, err = cmdDoctor(ctx, os.Args[2:])
	case "graph":
		code, err = cmdGraph(ctx, os.Args[2:])
	case "plan":
		code, err = cmdPlan(ctx, os.Args[2:])
	case "up":
		code, err = cmdUp(ctx, os.Args[2:])
	case "down":
		code, err = cmdDown(ctx, os.Args[2:])
	case "status":
		code, err = cmdStatus(ctx, os.Args[2:])
	case "resume":
		code, err = cmdResume(ctx, os.Args[2:])
	case "unlock":
		code, err = cmdUnlock(ctx, os.Args[2:])
	case "-h", "--help", "help":
		usage()
		os.Exit(exitOK)
	default:
		usage()
		os.Exit(exitUsage)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if code == exitOK {
			code = exitGenericFailure
		}
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprint(os.Stderr, `eks-lifecycle — orchestrates the eks-prod Terragrunt repo's infrastructure
and application lifecycle.

Usage:
  eks-lifecycle doctor  [--repo DIR] [--config FILE] [--profile NAME]
  eks-lifecycle graph   [--repo DIR] [--config FILE] [--down] [--format text|dot|json]
  eks-lifecycle plan    up|down [--repo DIR] [--config FILE] [--out DIR] [--include-retained]
  eks-lifecycle up      [--repo DIR] [--config FILE] [--plan DIR] [--yes] [--dry-run] [--only UNIT]
  eks-lifecycle down    [--repo DIR] [--config FILE] [--plan DIR] [--yes] [--include-retained]
                        [--non-interactive --confirm PHRASE] [--dry-run]
  eks-lifecycle status  [--repo DIR] [--config FILE]
  eks-lifecycle resume  [--repo DIR] [--config FILE] [--yes]
  eks-lifecycle unlock  --force   (remove a stuck lock whose holder is dead)

up/down/resume also take --parallelism N (default 8, $EKS_LIFECYCLE_PARALLELISM).

doctor/graph/status/plan never change anything. up/down are the only
commands that mutate infrastructure, and only by applying a saved plan.

Exit codes: 0 ok, 1 generic failure, 2 interrupted, 3 lock held by another
run, 4 usage error, 5 confirmation declined/required, 6 doctor found
blocking issues, 7 doctor found only warnings.
`)
}
