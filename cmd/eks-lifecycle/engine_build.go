package main

import (
	"log/slog"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/apps"
	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/orchestrator"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// buildEngine wires one orchestrator.Engine from config + the already
// discovered graph/app list — shared by up, down, and resume so the three
// commands can never drift apart in how they construct it.
func buildEngine(cfg *config.Config, g *tgraph.Graph, appList []apps.App, runner runx.Runner, profile string, planDir string, preplanned map[string]plannedUnit, logger *slog.Logger) *orchestrator.Engine {
	return &orchestrator.Engine{
		Graph:           g,
		Units:           &terragruntUnitExecutor{repoPath: cfg.Infra.RepoPath, planDir: planDir, runner: runner, preplanned: preplanned, profile: profile, stateBucket: cfg.Infra.AWS.StateBucket()},
		Manifests:       newManifestStepExecutor(cfg.Infra.RepoPath, runner, cfg.Infra.Manifests),
		Apps:            newAppStepExecutor(runner, appList),
		Locker:          buildLocker(cfg, runner, profile),
		History:         fileHistory{path: historyPath(cfg)},
		Retry:           orchestrator.DefaultRetryPolicy(),
		Logger:          logger,
		PostApplyHooks:  buildPostApplyHooks(cfg, g, runner, profile, logger),
		PostDeleteHooks: buildPostDeleteHooks(cfg, runner, profile, true), // down.go drops the kubectl part if the cluster is gone
		PreDeleteHooks:  buildPreDeleteHooks(cfg, runner),
		Parallelism:     engineParallelism,
		Environment:     cfg.Infra.AWS.AccountName,
	}
}

// buildLocker picks the lock backend from lifecycle.yaml (lock.backend).
func buildLocker(cfg *config.Config, runner runx.Runner, profile string) orchestrator.Locker {
	if cfg.Lock.Backend == "dynamodb" {
		return newDynamoLocker(cfg, runner, profile)
	}
	return fileLocker{path: lockPath(cfg)}
}

func newDynamoLocker(cfg *config.Config, runner runx.Runner, profile string) dynamoLocker {
	stale, err := time.ParseDuration(cfg.Lock.StaleAfter)
	if err != nil || stale <= 0 {
		stale = 3 * time.Hour // validated in config; defensive default
	}
	return dynamoLocker{
		runner: runner, profile: profile, region: cfg.Infra.AWS.Region,
		table: cfg.Lock.Table, key: cfg.Lock.Key, staleAfter: stale, now: time.Now,
	}
}
