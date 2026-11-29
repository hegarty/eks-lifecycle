package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

// cmdUnlock removes a stuck lifecycle lock. Only for a lock whose holder is
// known to be dead (e.g. a CodeBuild run killed before releasing it) and
// that hasn't yet passed lock.stale_after - removing a live run's lock lets
// a second operation run concurrently with it.
func cmdUnlock(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("unlock", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	force := fs.Bool("force", false, "required: confirm the lock's holder is no longer running")
	if err := fs.Parse(args); err != nil {
		return exitUsage, err
	}
	if !*force {
		return exitUsage, errors.New("unlock removes the lock unconditionally; re-run with --force once you've confirmed no up/down/resume is running")
	}
	cfg, err := c.loadConfig()
	if err != nil {
		return exitGenericFailure, err
	}
	switch cfg.Lock.Backend {
	case "dynamodb":
		if err := newDynamoLocker(cfg, runx.ExecRunner{}, c.profile).forceUnlock(ctx); err != nil {
			return exitGenericFailure, err
		}
		fmt.Printf("unlocked dynamodb://%s/%s\n", cfg.Lock.Table, cfg.Lock.Key)
	default:
		if err := os.Remove(lockPath(cfg)); err != nil && !os.IsNotExist(err) {
			return exitGenericFailure, err
		}
		fmt.Println("unlocked", lockPath(cfg))
	}
	return exitOK, nil
}
