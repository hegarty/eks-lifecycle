package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hegarty/eks-lifecycle/internal/awscli"
	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/runx"
	"github.com/hegarty/eks-lifecycle/internal/terragrunt"
	"github.com/hegarty/eks-lifecycle/internal/tgraph"
)

type severity int

const (
	sevOK severity = iota
	sevWarn
	sevBlock
)

func (s severity) String() string {
	switch s {
	case sevBlock:
		return "BLOCK"
	case sevWarn:
		return "WARN "
	default:
		return "ok   "
	}
}

type finding struct {
	severity severity
	message  string
}

// cmdDoctor validates tools, versions, authentication, target account/
// region, configuration, and repository paths — entirely read-only.
func cmdDoctor(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	skipNetwork := fs.Bool("skip-network", false, "skip checks requiring network access (git ls-remote for module tags)")
	if err := fs.Parse(args); err != nil {
		return exitUsage, err
	}

	runner := runx.ExecRunner{}
	var findings []finding
	add := func(sev severity, format string, a ...any) {
		findings = append(findings, finding{severity: sev, message: fmt.Sprintf(format, a...)})
	}

	// 1. Tool presence/version. kubectl uses --client: this check must not
	// require a reachable cluster, which doesn't exist yet on a fresh repo.
	for _, t := range []struct {
		name string
		args []string
	}{
		{"terragrunt", []string{"--version"}},
		{"terraform", []string{"--version"}},
		{"kubectl", []string{"version", "--client"}},
		{"helm", []string{"version"}},
		{"aws", []string{"--version"}},
		{"git", []string{"--version"}},
	} {
		res, err := runner.Run(ctx, runx.Cmd{Name: t.name, Args: t.args})
		if err != nil {
			add(sevBlock, "%s: not found or failed to run (%v)", t.name, err)
			continue
		}
		add(sevOK, "%s: %s", t.name, firstLine(res.Stdout+res.Stderr))
	}

	// 2. Config + repo.
	cfg, err := c.loadConfig()
	if err != nil {
		add(sevBlock, "lifecycle.yaml: %v", err)
		return report(findings)
	}
	if errs := cfg.Validate(validateExists); len(errs) > 0 {
		for _, e := range errs {
			add(sevBlock, "lifecycle.yaml: %v", e)
		}
	} else {
		add(sevOK, "lifecycle.yaml: valid")
	}

	units, err := terragrunt.Discover(ctx, runner, cfg.Infra.RepoPath)
	if err != nil {
		add(sevBlock, "terragrunt discovery: %v", err)
		return report(findings)
	}
	add(sevOK, "terragrunt discovery: %d units found under %s", len(units), cfg.Infra.RepoPath)

	// 3. Placeholder markers left in any discovered unit.
	placeholderCount := 0
	for _, u := range units {
		data, err := os.ReadFile(filepath.Join(cfg.Infra.RepoPath, u.Path, "terragrunt.hcl"))
		if err != nil {
			continue
		}
		if strings.Contains(string(data), "REPLACE_ME") {
			add(sevBlock, "%s: still has a REPLACE_ME placeholder — must be filled in before `up` can apply it", u.Path)
			placeholderCount++
		}
	}
	if placeholderCount == 0 {
		add(sevOK, "no REPLACE_ME placeholders found")
	}

	// 4. Module source resolution: $MODULE_SOURCE local checkout, or git tags.
	checkModuleSources(ctx, runner, cfg.Infra.RepoPath, units, *skipNetwork, add)

	// 5. AWS identity / account / region.
	id, err := awscli.CallerIdentity(ctx, runner, c.profile)
	if err != nil {
		add(sevWarn, "AWS identity: could not resolve (%v) — required before `up`/`down`", err)
	} else if id.Account != cfg.Infra.AWS.AccountID {
		add(sevBlock, "AWS identity resolves to account %s, expected %s — wrong profile/credentials active", id.Account, cfg.Infra.AWS.AccountID)
	} else {
		add(sevOK, "AWS identity: %s (account %s)", id.Arn, id.Account)

		// 6. State backend bootstrap.
		bucket := cfg.Infra.AWS.StateBucket()
		if ok, err := awscli.BucketExists(ctx, runner, c.profile, bucket); err != nil {
			add(sevWarn, "state bucket %s: could not check (%v)", bucket, err)
		} else if !ok {
			add(sevWarn, "state bucket %s does not exist yet — run the one-time bootstrap in eks-prod/README.md before `up`", bucket)
		} else {
			add(sevOK, "state bucket %s exists", bucket)
		}
		table := cfg.Infra.AWS.LockTable()
		if ok, err := awscli.TableExists(ctx, runner, c.profile, table); err != nil {
			add(sevWarn, "lock table %s: could not check (%v)", table, err)
		} else if !ok {
			add(sevWarn, "lock table %s does not exist yet — run the one-time bootstrap in eks-prod/README.md before `up`", table)
		} else {
			add(sevOK, "lock table %s exists", table)
		}
	}

	// 7. Local lock state.
	meta, held, err := lock.Peek(lockPath(cfg))
	if err != nil {
		add(sevWarn, "lock state: could not read (%v)", err)
	} else if held {
		add(sevBlock, "lock is held by pid %d (%s) running %q — another operation is in progress", meta.PID, meta.Hostname, meta.Operation)
	} else if meta.Operation != "" {
		add(sevWarn, "a stale lock from pid %d (%q) exists and will be reclaimed on next run", meta.PID, meta.Operation)
	} else {
		add(sevOK, "no lock held")
	}

	return report(findings)
}

func checkModuleSources(ctx context.Context, runner runx.Runner, repoPath string, units []tgraph.UnitDep, skipNetwork bool, add func(severity, string, ...any)) {
	type ref struct{ path, version string }
	seen := map[ref]bool{}
	for _, u := range units {
		mr, err := terragrunt.ReadModuleRef(filepath.Join(repoPath, u.Path))
		if err != nil {
			add(sevWarn, "%s: %v", u.Path, err)
			continue
		}
		seen[ref{mr.Path, mr.Version}] = true
	}

	if moduleSource := os.Getenv("MODULE_SOURCE"); moduleSource != "" {
		add(sevOK, "MODULE_SOURCE=%s is set — module sources resolve to this local checkout; ?ref= tags are ignored", moduleSource)
		for r := range seen {
			dir := filepath.Join(moduleSource, r.path)
			if _, err := os.Stat(dir); err != nil {
				add(sevBlock, "MODULE_SOURCE is set but %s does not exist under it", r.path)
			}
		}
		return
	}

	add(sevWarn, "MODULE_SOURCE is not set — module sources resolve to tagged refs on hegarty/terraform; checking tags exist")
	if skipNetwork {
		add(sevWarn, "--skip-network: skipping git tag verification for %d module ref(s)", len(seen))
		return
	}
	for r := range seen {
		tag := fmt.Sprintf("refs/tags/%s/v%s", r.path, r.version)
		res, err := runner.Run(ctx, runx.Cmd{Name: "git", Args: []string{"ls-remote", "--tags", "git@github.com:hegarty/terraform.git", tag}})
		if err != nil {
			add(sevWarn, "could not verify tag %s/v%s (%v) — network/SSH access to hegarty/terraform may be unavailable", r.path, r.version, err)
			continue
		}
		if strings.TrimSpace(res.Stdout) == "" {
			add(sevBlock, "tag %s/v%s does not exist on hegarty/terraform yet — bootstrap-tag it (see docs/terraform-versioning.md) or set $MODULE_SOURCE for local iteration", r.path, r.version)
		} else {
			add(sevOK, "tag %s/v%s exists", r.path, r.version)
		}
	}
}

func report(findings []finding) (int, error) {
	worst := sevOK
	for _, f := range findings {
		fmt.Printf("[%s] %s\n", f.severity, f.message)
		if f.severity > worst {
			worst = f.severity
		}
	}
	blocks, warns := 0, 0
	for _, f := range findings {
		switch f.severity {
		case sevBlock:
			blocks++
		case sevWarn:
			warns++
		}
	}
	fmt.Printf("\n%d check(s), %d blocking, %d warning(s)\n", len(findings), blocks, warns)
	switch worst {
	case sevBlock:
		return exitDoctorBlocking, nil
	case sevWarn:
		return exitDoctorWarnings, nil
	default:
		return exitOK, nil
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
