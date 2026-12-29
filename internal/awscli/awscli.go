// Package awscli wraps the installed `aws` CLI for the narrow set of
// read-only checks this program needs (identity, state-backend existence,
// secret/cluster/instance metadata). It never manages AWS resources that
// Terraform already owns — that stays Terraform's job — and it shells out
// to the CLI rather than linking the AWS SDK, consistent with every other
// package in this program.
package awscli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

type Identity struct {
	Account string `json:"Account"`
	Arn     string `json:"Arn"`
	UserID  string `json:"UserId"`
}

// CallerIdentity runs `aws sts get-caller-identity`. A failure here
// (NoCredentialProviders, ExpiredToken, etc.) is always a real error — there
// is no "doesn't exist" case to swallow.
func CallerIdentity(ctx context.Context, r runx.Runner, profile string) (Identity, error) {
	args := []string{"sts", "get-caller-identity", "--output", "json"}
	args = withProfile(args, profile)
	res, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args})
	if err != nil {
		return Identity{}, fmt.Errorf("aws sts get-caller-identity: %w", err)
	}
	var id Identity
	if err := json.Unmarshal([]byte(res.Stdout), &id); err != nil {
		return Identity{}, fmt.Errorf("parsing caller identity: %w", err)
	}
	return id, nil
}

// notFoundMarkers are substrings AWS CLI commands print on stderr for a
// "this doesn't exist" result, as opposed to an auth/permission failure. Each
// Exists-style check below only treats a nonzero exit as "doesn't exist" when
// stderr contains one of these — anything else (AccessDenied, expired
// credentials, throttling) is surfaced as a real error instead of a false
// "not found".
var notFoundMarkers = []string{
	"Not Found",
	"404",
	"ResourceNotFoundException",
	"NoSuchBucket",
	"NoSuchEntity",
	"SecretNotFoundException",
}

func looksNotFound(stderr string) bool {
	for _, m := range notFoundMarkers {
		if strings.Contains(stderr, m) {
			return true
		}
	}
	return false
}

func existsCheck(ctx context.Context, r runx.Runner, cmd runx.Cmd) (bool, error) {
	_, err := r.Run(ctx, cmd)
	if err == nil {
		return true, nil
	}
	var exitErr *runx.ExitError
	if errors.As(err, &exitErr) && looksNotFound(exitErr.Result.Stderr) {
		return false, nil
	}
	return false, fmt.Errorf("checking %s: %w", cmd, err)
}

// BucketExists runs `aws s3api head-bucket`.
func BucketExists(ctx context.Context, r runx.Runner, profile, bucket string) (bool, error) {
	args := withProfile([]string{"s3api", "head-bucket", "--bucket", bucket}, profile)
	return existsCheck(ctx, r, runx.Cmd{Name: "aws", Args: args})
}

// ObjectExists runs `aws s3api head-object` — used to answer "has this
// Terragrunt unit ever been applied?" directly from its known state-object
// key, without needing `terragrunt init` (and therefore without needing
// module source/tags to resolve at all).
func ObjectExists(ctx context.Context, r runx.Runner, profile, bucket, key string) (bool, error) {
	args := withProfile([]string{"s3api", "head-object", "--bucket", bucket, "--key", key}, profile)
	return existsCheck(ctx, r, runx.Cmd{Name: "aws", Args: args})
}

// TableExists runs `aws dynamodb describe-table`.
func TableExists(ctx context.Context, r runx.Runner, profile, table string) (bool, error) {
	args := withProfile([]string{"dynamodb", "describe-table", "--table-name", table}, profile)
	return existsCheck(ctx, r, runx.Cmd{Name: "aws", Args: args})
}

// SecretExists runs `aws secretsmanager describe-secret` — metadata only,
// never fetches the secret value.
func SecretExists(ctx context.Context, r runx.Runner, profile, secretID string) (bool, error) {
	args := withProfile([]string{"secretsmanager", "describe-secret", "--secret-id", secretID}, profile)
	return existsCheck(ctx, r, runx.Cmd{Name: "aws", Args: args})
}

type ClusterStatus struct {
	Status   string `json:"status"`
	Endpoint string `json:"endpoint"`
}

// DescribeCluster runs `aws eks describe-cluster`.
func DescribeCluster(ctx context.Context, r runx.Runner, profile, region, name string) (ClusterStatus, error) {
	args := []string{"eks", "describe-cluster", "--name", name, "--region", region, "--output", "json"}
	args = withProfile(args, profile)
	res, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args})
	if err != nil {
		return ClusterStatus{}, fmt.Errorf("aws eks describe-cluster: %w", err)
	}
	var wrapper struct {
		Cluster ClusterStatus `json:"cluster"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &wrapper); err != nil {
		return ClusterStatus{}, fmt.Errorf("parsing describe-cluster output: %w", err)
	}
	return wrapper.Cluster, nil
}

// UpdateKubeconfig runs `aws eks update-kubeconfig` — idempotent, writes a
// kubeconfig context pointing at the cluster. Not a mutation of any AWS
// resource; this program otherwise never manages kubeconfig.
func UpdateKubeconfig(ctx context.Context, r runx.Runner, profile, region, clusterName string) error {
	args := []string{"eks", "update-kubeconfig", "--name", clusterName, "--region", region}
	args = withProfile(args, profile)
	if _, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args, Stream: true}); err != nil {
		return fmt.Errorf("aws eks update-kubeconfig: %w", err)
	}
	return nil
}

// InstancesWithTag runs `aws ec2 describe-instances` filtered by a tag,
// returning instance IDs — used to poll for Karpenter-managed nodes actually
// terminating during teardown before the cluster/IAM beneath them is removed.
func InstancesWithTag(ctx context.Context, r runx.Runner, profile, region, tagKey, tagValue string) ([]string, error) {
	args := []string{
		"ec2", "describe-instances",
		"--region", region,
		"--filters",
		fmt.Sprintf("Name=tag:%s,Values=%s", tagKey, tagValue),
		"Name=instance-state-name,Values=pending,running,shutting-down,stopping,stopped",
		"--query", "Reservations[].Instances[].InstanceId",
		"--output", "json",
	}
	args = withProfile(args, profile)
	res, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args})
	if err != nil {
		return nil, fmt.Errorf("aws ec2 describe-instances: %w", err)
	}
	var ids []string
	if err := json.Unmarshal([]byte(res.Stdout), &ids); err != nil {
		return nil, fmt.Errorf("parsing describe-instances output: %w", err)
	}
	return ids, nil
}

// ConfiguredRegion runs `aws configure get region`, returning "" (not an
// error) if the profile has no region configured.
func ConfiguredRegion(ctx context.Context, r runx.Runner, profile string) (string, error) {
	args := withProfile([]string{"configure", "get", "region"}, profile)
	res, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args})
	if err != nil {
		var exitErr *runx.ExitError
		if errors.As(err, &exitErr) && exitErr.Result.ExitCode == 1 && strings.TrimSpace(exitErr.Result.Stdout) == "" {
			return "", nil
		}
		return "", fmt.Errorf("aws configure get region: %w", err)
	}
	return strings.TrimSpace(res.Stdout), nil
}

func withProfile(args []string, profile string) []string {
	if profile == "" {
		return args
	}
	return append(args, "--profile", profile)
}

// ManagedResourceCount reads a Terraform state object straight from S3 and
// counts managed resources that still have instances (data sources and
// empty resources don't count). A missing object counts as 0.
//
// Used by `down` to recognise a unit that is already fully destroyed
// WITHOUT running Terragrunt in it: once a unit's own dependencies have been
// destroyed (e.g. resuming a teardown that died part-way), Terragrunt can't
// even parse it ("dependency ... detected no outputs"), so asking Terragrunt
// would fail instead of reporting "nothing to do".
func ManagedResourceCount(ctx context.Context, r runx.Runner, profile, bucket, key string) (int, error) {
	exists, err := ObjectExists(ctx, r, profile, bucket, key)
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	args := withProfile([]string{"s3", "cp", "s3://" + bucket + "/" + key, "-"}, profile)
	res, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args})
	if err != nil {
		return 0, fmt.Errorf("reading state s3://%s/%s: %w", bucket, key, err)
	}
	var state struct {
		Resources []struct {
			Mode      string            `json:"mode"`
			Instances []json.RawMessage `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &state); err != nil {
		return 0, fmt.Errorf("parsing state s3://%s/%s: %w", bucket, key, err)
	}
	n := 0
	for _, rs := range state.Resources {
		if rs.Mode == "managed" && len(rs.Instances) > 0 {
			n++
		}
	}
	return n, nil
}

// ServiceAccount is one Kubernetes service account with an EKS Pod Identity
// association.
type ServiceAccount struct {
	Namespace string `json:"namespace"`
	Name      string `json:"serviceAccount"`
}

// PodIdentityServiceAccounts runs `aws eks list-pod-identity-associations`
// and returns the service accounts that have one. Read-only.
func PodIdentityServiceAccounts(ctx context.Context, r runx.Runner, profile, region, clusterName string) ([]ServiceAccount, error) {
	args := []string{"eks", "list-pod-identity-associations", "--cluster-name", clusterName, "--region", region,
		"--query", "associations[].{namespace: namespace, serviceAccount: serviceAccount}", "--output", "json"}
	args = withProfile(args, profile)
	res, err := r.Run(ctx, runx.Cmd{Name: "aws", Args: args})
	if err != nil {
		return nil, fmt.Errorf("aws eks list-pod-identity-associations: %w", err)
	}
	var out []ServiceAccount
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return nil, fmt.Errorf("parsing list-pod-identity-associations output: %w", err)
	}
	return out, nil
}
