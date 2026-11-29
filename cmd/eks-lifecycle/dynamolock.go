package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

// dynamoLocker is a lock shared by every runner (laptop, CodeBuild) via one
// item in a DynamoDB table, taken with a conditional write. It exists
// because the up and down pipelines are separate CodePipelines - CodePipeline
// only serialises executions WITHIN a pipeline - and a manual laptop run can
// overlap either of them.
//
// Semantics:
//   - Acquire succeeds only if no item exists, or the existing one is older
//     than staleAfter (its holder crashed or was killed - e.g. a CodeBuild
//     timeout). staleAfter must exceed the longest possible run.
//   - Release deletes the item only if we still own it (owner token), so a
//     run whose lock was legitimately taken over can't delete the new one.
//   - `eks-lifecycle unlock --force` deletes it unconditionally (operator
//     escape hatch).
type dynamoLocker struct {
	runner     runx.Runner
	profile    string
	region     string
	table      string
	key        string
	staleAfter time.Duration
	now        func() time.Time
}

func (d dynamoLocker) awsArgs(args ...string) []string {
	args = append(args, "--region", d.region, "--output", "json")
	if d.profile != "" {
		args = append(args, "--profile", d.profile)
	}
	return args
}

func (d dynamoLocker) Acquire(meta lock.Meta) (func() error, error) {
	ctx := context.Background()
	now := d.now()
	token, err := randomToken()
	if err != nil {
		return nil, err
	}

	item, _ := json.Marshal(map[string]map[string]string{
		"LockID":    {"S": d.key},
		"Owner":     {"S": token},
		"Operation": {"S": meta.Operation},
		"Host":      {"S": hostname()},
		"StartedAt": {"N": strconv.FormatInt(now.Unix(), 10)},
	})
	values, _ := json.Marshal(map[string]map[string]string{
		":cutoff": {"N": strconv.FormatInt(now.Add(-d.staleAfter).Unix(), 10)},
	})
	_, err = d.runner.Run(ctx, runx.Cmd{Name: "aws", Args: d.awsArgs("dynamodb", "put-item",
		"--table-name", d.table,
		"--item", string(item),
		"--condition-expression", "attribute_not_exists(LockID) OR StartedAt < :cutoff",
		"--expression-attribute-values", string(values),
	)})
	if err != nil {
		var exitErr *runx.ExitError
		if errors.As(err, &exitErr) && strings.Contains(exitErr.Result.Stderr, "ConditionalCheckFailedException") {
			return nil, &lock.ErrHeld{Path: "dynamodb://" + d.table + "/" + d.key, By: d.holder(ctx)}
		}
		return nil, fmt.Errorf("acquiring lock %s in DynamoDB table %s: %w", d.key, d.table, err)
	}

	release := func() error {
		values, _ := json.Marshal(map[string]map[string]string{":o": {"S": token}})
		key, _ := json.Marshal(map[string]map[string]string{"LockID": {"S": d.key}})
		// "Owner" is a DynamoDB reserved word: it must go through an
		// expression attribute name, or the call fails validation and the
		// lock is never released (found on the first pipeline run).
		names, _ := json.Marshal(map[string]string{"#o": "Owner"})
		_, err := d.runner.Run(context.Background(), runx.Cmd{Name: "aws", Args: d.awsArgs("dynamodb", "delete-item",
			"--table-name", d.table,
			"--key", string(key),
			"--condition-expression", "#o = :o",
			"--expression-attribute-names", string(names),
			"--expression-attribute-values", string(values),
		)})
		var exitErr *runx.ExitError
		if errors.As(err, &exitErr) && strings.Contains(exitErr.Result.Stderr, "ConditionalCheckFailedException") {
			return nil // taken over after going stale - not ours to delete any more
		}
		return err
	}
	return release, nil
}

// holder reads the current lock item for the "held by" message (best effort).
func (d dynamoLocker) holder(ctx context.Context) lock.Meta {
	key, _ := json.Marshal(map[string]map[string]string{"LockID": {"S": d.key}})
	res, err := d.runner.Run(ctx, runx.Cmd{Name: "aws", Args: d.awsArgs("dynamodb", "get-item", "--table-name", d.table, "--key", string(key), "--consistent-read")})
	if err != nil {
		return lock.Meta{}
	}
	var out struct {
		Item map[string]map[string]string `json:"Item"`
	}
	if json.Unmarshal([]byte(res.Stdout), &out) != nil {
		return lock.Meta{}
	}
	started, _ := strconv.ParseInt(out.Item["StartedAt"]["N"], 10, 64)
	return lock.Meta{Hostname: out.Item["Host"]["S"], Operation: out.Item["Operation"]["S"], StartedAt: time.Unix(started, 0)}
}

// forceUnlock deletes the lock item unconditionally.
func (d dynamoLocker) forceUnlock(ctx context.Context) error {
	key, _ := json.Marshal(map[string]map[string]string{"LockID": {"S": d.key}})
	_, err := d.runner.Run(ctx, runx.Cmd{Name: "aws", Args: d.awsArgs("dynamodb", "delete-item", "--table-name", d.table, "--key", string(key))})
	return err
}

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating lock token: %w", err)
	}
	return hex.EncodeToString(b), nil
}
