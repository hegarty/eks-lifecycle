package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/lock"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func testLocker(r runx.Runner) dynamoLocker {
	return dynamoLocker{runner: r, region: "us-east-1", table: "tf-locks", key: "eks-lifecycle/test",
		staleAfter: 3 * time.Hour, now: func() time.Time { return time.Unix(1_000_000, 0) }}
}

func TestDynamoLock_AcquireAndReleaseOwnLock(t *testing.T) {
	r := runx.NewFakeRunner()
	r.Expect(runx.Expectation{Times: 1, Match: isSub("put-item"), Result: runx.Result{}})
	r.Expect(runx.Expectation{Times: 1, Match: isSub("delete-item"), Result: runx.Result{}})

	release, err := testLocker(r).Acquire(lock.Meta{Operation: "up"})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	calls := r.Calls()
	put := strings.Join(calls[0].Args, " ")
	if !strings.Contains(put, "attribute_not_exists(LockID) OR StartedAt < :cutoff") || !strings.Contains(put, `"N":"989200"`) {
		t.Errorf("put-item must be conditional with cutoff now-3h (989200): %s", put)
	}
	del := strings.Join(calls[1].Args, " ")
	if !strings.Contains(del, "#o = :o") || !strings.Contains(del, `{"#o":"Owner"}`) {
		t.Errorf("release must only delete our own lock, via an attribute name (Owner is reserved): %s", del)
	}
	// Guard against any DynamoDB reserved word appearing bare in an expression.
	for _, c := range calls {
		for i, a := range c.Args {
			if strings.HasSuffix(a, "-expression") && i+1 < len(c.Args) && strings.Contains(c.Args[i+1], "Owner") {
				t.Errorf("reserved word Owner used directly in %s: %s", a, c.Args[i+1])
			}
		}
	}
}

func TestDynamoLock_HeldReturnsErrHeld(t *testing.T) {
	r := runx.NewFakeRunner()
	held := runx.Result{ExitCode: 254, Stderr: "An error occurred (ConditionalCheckFailedException) when calling the PutItem operation"}
	r.Expect(runx.Expectation{Times: 1, Match: isSub("put-item"), Result: held, Err: &runx.ExitError{Result: held}})
	r.Expect(runx.Expectation{Times: 1, Match: isSub("get-item"), Result: runx.Result{Stdout: `{"Item":{"Host":{"S":"codebuild-x"},"Operation":{"S":"down"},"StartedAt":{"N":"999000"}}}`}})

	_, err := testLocker(r).Acquire(lock.Meta{Operation: "up"})
	var h *lock.ErrHeld
	if !errors.As(err, &h) {
		t.Fatalf("expected *lock.ErrHeld, got %v", err)
	}
	if h.By.Hostname != "codebuild-x" || h.By.Operation != "down" {
		t.Errorf("holder not reported: %+v", h.By)
	}
}

func isSub(sub string) func(runx.Cmd) bool {
	return func(c runx.Cmd) bool { return c.Name == "aws" && len(c.Args) > 1 && c.Args[1] == sub }
}
