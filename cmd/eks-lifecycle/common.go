package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/hegarty/eks-lifecycle/internal/apps"
	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/terragrunt"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

// Exit codes. Documented in README.md — keep the two in sync.
const (
	exitOK                 = 0
	exitGenericFailure     = 1
	exitInterrupted        = 2
	exitLockHeld           = 3
	exitUsage              = 4
	exitConfirmationNeeded = 5
	exitDoctorBlocking     = 6
	exitDoctorWarnings     = 7
)

// common holds the flags every subcommand accepts.
type common struct {
	repo       string
	configPath string
	profile    string
	logLevel   string
	jsonLogs   bool
}

func addCommonFlags(fs *flag.FlagSet, c *common) {
	fs.StringVar(&c.repo, "repo", os.Getenv("EKS_LIFECYCLE_REPO"), "path to the eks-prod Terragrunt checkout (overrides lifecycle.yaml infra.repo_path)")
	fs.StringVar(&c.configPath, "config", envOr("EKS_LIFECYCLE_CONFIG", "lifecycle.yaml"), "path to lifecycle.yaml")
	fs.StringVar(&c.profile, "profile", os.Getenv("AWS_PROFILE"), "AWS CLI profile")
	fs.StringVar(&c.logLevel, "log-level", "info", "log level: debug|info|warn|error")
	fs.BoolVar(&c.jsonLogs, "json-logs", false, "emit structured JSON logs instead of text")
	fs.IntVar(&engineParallelism, "parallelism", envInt("EKS_LIFECYCLE_PARALLELISM", 8), "max steps run concurrently by up/down/resume (independent units only; 1 = sequential)")
}

// engineParallelism is set by the --parallelism flag (one subcommand runs
// per process) and read by buildEngine.
var engineParallelism = 8

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func (c *common) loadConfig() (*config.Config, error) {
	cfg, err := config.Load(c.configPath)
	if err != nil {
		return nil, err
	}
	if c.repo != "" {
		cfg.Infra.RepoPath = c.repo
	}
	if abs, err := filepath.Abs(cfg.Infra.RepoPath); err == nil {
		cfg.Infra.RepoPath = abs
	}
	return cfg, nil
}

func (c *common) logger() *slog.Logger {
	level := parseLevel(c.logLevel)
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	if c.jsonLogs {
		h = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(h)
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// buildGraph discovers the Terragrunt unit graph from the repo itself and
// merges it with lifecycle.yaml's overrides, manifest step, and application
// entries.
func buildGraph(ctx context.Context, r runx.Runner, cfg *config.Config) (*tgraph.Graph, []apps.App, error) {
	units, err := terragrunt.Discover(ctx, r, cfg.Infra.RepoPath)
	if err != nil {
		return nil, nil, fmt.Errorf("discovering Terragrunt units: %w", err)
	}

	overrides := make(map[string]tgraph.Override, len(cfg.Infra.Overrides))
	for _, ov := range cfg.Infra.Overrides {
		overrides[ov.Path] = tgraph.Override{
			Tier:           tgraph.Tier(ov.Tier),
			Retain:         ov.Retain,
			RetainReason:   ov.RetainReason,
			ExtraDependsOn: ov.ExtraDependsOn,
		}
	}

	// Every Secrets Manager unit is protected, whether or not lifecycle.yaml
	// lists it: a newly added secret unit must never be destroyed by a
	// default down (2026-12-29: one was, and only IAM's explicit deny on
	// DeleteSecret stopped it).
	for _, u := range units {
		if !terragrunt.IsSecretsManagerUnit(filepath.Join(cfg.Infra.RepoPath, u.Path)) {
			continue
		}
		ov := overrides[u.Path]
		ov.Protected = true
		ov.ProtectedReason = "Secrets Manager secret: values are populated out of band and are never destroyed by eks-lifecycle"
		overrides[u.Path] = ov
	}

	manifests := make([]tgraph.ManifestSpec, 0, len(cfg.Infra.Manifests))
	for _, m := range cfg.Infra.Manifests {
		manifests = append(manifests, tgraph.ManifestSpec{
			ID:        manifestNodeID(m.Name),
			DependsOn: m.DependsOn,
			Retain:    m.Retain,
		})
	}

	appList := apps.FromConfig(cfg.Applications)
	appSpecs := apps.GraphSpecs(appList)

	g, err := tgraph.Build(units, manifests, appSpecs, overrides)
	if err != nil {
		return nil, nil, fmt.Errorf("building execution graph: %w", err)
	}
	return g, appList, nil
}

func manifestNodeID(name string) string { return "manifest:" + name }

// planDir is where saved terragrunt plan files for one invocation live —
// always a fresh temp directory, never inside the Terragrunt repo itself.
func newPlanDir() (string, error) {
	return os.MkdirTemp("", "eks-lifecycle-plan-")
}

func unitSlug(unitID string) string { return strings.ReplaceAll(unitID, "/", "_") }

func lockPath(cfg *config.Config) string {
	return filepath.Join(cfg.Lock.Dir, cfg.Infra.AWS.AccountName+".lock")
}

func historyPath(cfg *config.Config) string {
	return filepath.Join(cfg.Lock.Dir, cfg.Infra.AWS.AccountName+".history.jsonl")
}

func printErr(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// hostname best-effort; used only for lock metadata display.
func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown-host"
	}
	return h
}
