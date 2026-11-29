// Package config loads and validates lifecycle.yaml: where the target
// Terragrunt repo lives, the tier/retention/extra-dependency overrides
// Terragrunt's own graph can't express, the one kubectl-applied manifest
// step, and the application manifest.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Version      int          `yaml:"version"`
	Infra        InfraSpec    `yaml:"infra"`
	Applications []AppEntry   `yaml:"applications"`
	Confirmation Confirmation `yaml:"confirmation"`
	Lock         LockSpec     `yaml:"lock"`
}

type InfraSpec struct {
	RepoPath  string          `yaml:"repo_path"`
	AWS       AWSSpec         `yaml:"aws"`
	Overrides []UnitOverride  `yaml:"overrides"`
	Manifests []ManifestEntry `yaml:"manifests"`

	// Readiness wiring: optional node IDs the orchestrator attaches specific,
	// non-generic readiness/cleanup waits to. Left empty, `up`/`down` simply
	// skip that wait (with a warning) rather than failing — the engine itself
	// has no EKS/Karpenter-specific knowledge; these fields are how cmd/
	// wires that knowledge in from configuration instead of hardcoding it.
	ClusterName       string `yaml:"cluster_name"`       // e.g. "eks-prod"
	ClusterUnit       string `yaml:"cluster_unit"`       // e.g. "us-east-1/eks/cluster"
	NodeGroupUnit     string `yaml:"node_group_unit"`    // e.g. "us-east-1/eks/system_node_group"
	KarpenterManifest string `yaml:"karpenter_manifest"` // e.g. "manifest:karpenter-crds"

	// PersistentVolumesUnit is the unit that creates the static PVs for the
	// retained EBS volumes (e.g. "us-east-1/eks/storage/static_pvs").
	// Before it is torn down, every PVC bound to a PV matching
	// PersistentVolumeSelector is deleted: the pv-protection finalizer
	// blocks deleting a PV while its PVC exists, and StatefulSet PVCs
	// outlive `helm uninstall`. PVs are Retain, so no data is touched.
	PersistentVolumesUnit    string `yaml:"persistent_volumes_unit"`
	PersistentVolumeSelector string `yaml:"persistent_volume_selector"` // label selector, e.g. "eks-prod/persistent=true"
}

type AWSSpec struct {
	AccountID   string `yaml:"account_id"`
	Region      string `yaml:"region"`
	AccountName string `yaml:"account_name"` // used only to derive the Terraform state bucket name, per this repo's `tf-state-<account_name>-<account_id>-<region>` convention
}

// UnitOverride carries per-unit metadata Terragrunt's own dependency graph
// cannot express: which tier it belongs to, whether it's retained across a
// `down`, and any extra dependency edges for hidden ordering requirements
// (e.g. a Helm addon that needs a schedulable node but has no `dependency`
// block on the node group unit).
type UnitOverride struct {
	Path           string   `yaml:"path"`
	Tier           string   `yaml:"tier"` // "foundation" | "disposable"; default disposable
	Retain         bool     `yaml:"retain"`
	RetainReason   string   `yaml:"retain_reason"`
	ExtraDependsOn []string `yaml:"extra_depends_on"`
}

// ManifestEntry is a kubectl-applied step that lives outside Terragrunt
// entirely (Karpenter's NodePool/EC2NodeClass).
type ManifestEntry struct {
	Name       string   `yaml:"name"`
	Path       string   `yaml:"path"` // relative to Infra.RepoPath
	ApplyArgs  []string `yaml:"apply"`
	DeleteArgs []string `yaml:"delete"`
	DependsOn  []string `yaml:"depends_on"`
	Retain     bool     `yaml:"retain"`
}

// AppEntry is one application manifest entry. Status "not_ready" means Deploy
// is intentionally nil — the orchestrator skips it with a warning rather
// than failing `up`. Status "example" marks entries that exist purely to
// exercise the mechanism in tests, never real infrastructure.
type AppEntry struct {
	Name           string   `yaml:"name"`
	RepoPath       string   `yaml:"repo_path"`
	Namespace      string   `yaml:"namespace"`
	Status         string   `yaml:"status"` // "ready" | "not_ready" | "example"
	DependsOnInfra []string `yaml:"depends_on_infra"`
	DependsOnApps  []string `yaml:"depends_on_apps"`
	Deploy         []string `yaml:"deploy"`
	Readiness      []string `yaml:"readiness"`
	Teardown       []string `yaml:"teardown"`
	TimeoutSeconds int      `yaml:"timeout_seconds"`
	Retries        int      `yaml:"retries"`
	Retention      string   `yaml:"retention"`
}

type Confirmation struct {
	DestroyPhrase string `yaml:"destroy_phrase"`
}

type LockSpec struct {
	Dir string `yaml:"dir"`

	// Backend is "file" (default; one machine only) or "dynamodb" (shared by
	// every runner - laptop and CodeBuild - so a scheduled pipeline and a
	// manual run can never overlap).
	Backend string `yaml:"backend"`
	// DynamoDB settings (backend: dynamodb). Table defaults to the
	// Terraform lock table (partition key LockID); Key defaults to
	// "eks-lifecycle/<account_name>", which cannot collide with Terraform's
	// own "<bucket>/<key>" lock items.
	Table string `yaml:"table"`
	Key   string `yaml:"key"`
	// StaleAfter: a lock older than this is treated as abandoned (its holder
	// crashed or was killed) and may be taken over. Must exceed the longest
	// possible run, e.g. the CodeBuild timeout. Default 3h.
	StaleAfter string `yaml:"stale_after"`
}

// StateBucket and LockTable return this environment's Terraform remote-state
// backend names, per the `tf-state-<account_name>-<account_id>-<region>`
// bucket / fixed `tf-locks` table convention established in this repo's
// root.hcl.
func (a AWSSpec) StateBucket() string {
	return fmt.Sprintf("tf-state-%s-%s-%s", a.AccountName, a.AccountID, a.Region)
}

func (a AWSSpec) LockTable() string { return "tf-locks" }

// StateKey returns the state-object key for a given Terragrunt unit path,
// per root.hcl's `key = "${path_relative_to_include()}/tf.tfstate"`.
func StateKey(unitID string) string {
	return unitID + "/tf.tfstate"
}

// Load reads and parses path, applying defaults. It does not validate —
// call Validate separately so callers (doctor) can decide how to report
// problems.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	cfg.applyDefaults()
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Infra.AWS.Region == "" {
		c.Infra.AWS.Region = "us-east-1"
	}
	if c.Infra.AWS.AccountName == "" {
		c.Infra.AWS.AccountName = "eks-prod"
	}
	if c.Lock.Dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			c.Lock.Dir = filepath.Join(home, ".local", "state", "eks-lifecycle")
		}
	}
	if c.Lock.Backend == "" {
		c.Lock.Backend = "file"
	}
	if c.Lock.Table == "" {
		c.Lock.Table = c.Infra.AWS.LockTable()
	}
	if c.Lock.Key == "" {
		c.Lock.Key = "eks-lifecycle/" + c.Infra.AWS.AccountName
	}
	if c.Lock.StaleAfter == "" {
		c.Lock.StaleAfter = "3h"
	}
	if c.Confirmation.DestroyPhrase == "" {
		c.Confirmation.DestroyPhrase = "eks-prod"
	}
	for i := range c.Infra.Overrides {
		if c.Infra.Overrides[i].Tier == "" {
			c.Infra.Overrides[i].Tier = "disposable"
		}
	}
}

// ExistsFunc checks whether a filesystem path exists; injected so Validate
// stays testable without touching the real filesystem.
type ExistsFunc func(path string) bool

func DefaultExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

var accountIDPattern = regexp.MustCompile(`^\d{12}$`)

// Validate returns every problem found, not just the first, so `doctor` can
// report a complete list in one pass.
func (c *Config) Validate(exists ExistsFunc) []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.Version != 1 {
		add("config version must be 1, got %d", c.Version)
	}
	if c.Lock.Backend != "file" && c.Lock.Backend != "dynamodb" {
		add("lock.backend must be \"file\" or \"dynamodb\", got %q", c.Lock.Backend)
	}
	if _, err := time.ParseDuration(c.Lock.StaleAfter); err != nil {
		add("lock.stale_after %q is not a duration: %v", c.Lock.StaleAfter, err)
	}
	if c.Infra.RepoPath == "" {
		add("infra.repo_path is required")
	} else {
		if !exists(c.Infra.RepoPath) {
			add("infra.repo_path %q does not exist", c.Infra.RepoPath)
		} else if !exists(filepath.Join(c.Infra.RepoPath, "root.hcl")) {
			add("infra.repo_path %q does not look like a Terragrunt repo (no root.hcl)", c.Infra.RepoPath)
		}
	}
	if !accountIDPattern.MatchString(c.Infra.AWS.AccountID) {
		add("infra.aws.account_id must be a 12-digit AWS account id, got %q", c.Infra.AWS.AccountID)
	}
	if c.Infra.AWS.Region == "" {
		add("infra.aws.region is required")
	}

	seenPaths := map[string]bool{}
	for _, ov := range c.Infra.Overrides {
		if ov.Path == "" {
			add("an infra.overrides entry is missing path")
			continue
		}
		if seenPaths[ov.Path] {
			add("infra.overrides has a duplicate entry for path %q", ov.Path)
		}
		seenPaths[ov.Path] = true
		if ov.Tier != "foundation" && ov.Tier != "disposable" {
			add("infra.overrides[%s].tier must be \"foundation\" or \"disposable\", got %q", ov.Path, ov.Tier)
		}
		if ov.Retain && ov.RetainReason == "" {
			add("infra.overrides[%s] sets retain=true but no retain_reason", ov.Path)
		}
	}

	seenManifests := map[string]bool{}
	for _, m := range c.Infra.Manifests {
		if m.Name == "" {
			add("an infra.manifests entry is missing name")
			continue
		}
		if seenManifests[m.Name] {
			add("infra.manifests has a duplicate entry named %q", m.Name)
		}
		seenManifests[m.Name] = true
		if len(m.ApplyArgs) == 0 {
			add("infra.manifests[%s].apply must be a non-empty argv", m.Name)
		}
		if len(m.DeleteArgs) == 0 {
			add("infra.manifests[%s].delete must be a non-empty argv", m.Name)
		}
	}

	seenApps := map[string]bool{}
	for _, a := range c.Applications {
		if a.Name == "" {
			add("an applications entry is missing name")
			continue
		}
		if seenApps[a.Name] {
			add("applications has a duplicate entry named %q", a.Name)
		}
		seenApps[a.Name] = true

		switch a.Status {
		case "ready":
			if len(a.Deploy) == 0 {
				add("applications[%s] has status=ready but no deploy command", a.Name)
			}
			if len(a.Readiness) == 0 {
				add("applications[%s] has status=ready but no readiness command", a.Name)
			}
			if a.RepoPath != "" && !exists(a.RepoPath) {
				add("applications[%s].repo_path %q does not exist", a.Name, a.RepoPath)
			}
		case "not_ready", "example":
			// deploy/readiness/teardown are expected to be nil or
			// example-only; nothing further required.
		default:
			add("applications[%s].status must be \"ready\", \"not_ready\", or \"example\", got %q", a.Name, a.Status)
		}
	}

	if c.Confirmation.DestroyPhrase == "" {
		add("confirmation.destroy_phrase must not be empty")
	}

	return errs
}
