package main

import (
	"context"
	"testing"

	"github.com/hegarty/eks-lifecycle/internal/config"
	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func downTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Infra.ClusterName = "c"
	cfg.Infra.AWS.Region = "us-east-1"
	return cfg
}

func TestPrepareClusterAccess_ActiveWritesKubeconfig(t *testing.T) {
	r := runx.NewFakeRunner()
	r.Expect(runx.Expectation{Times: 1, Match: isSub("describe-cluster"), Result: runx.Result{Stdout: `{"cluster":{"status":"ACTIVE"}}`}})
	r.Expect(runx.Expectation{Times: 1, Match: isSub("update-kubeconfig"), Result: runx.Result{}})

	up, err := prepareClusterAccess(context.Background(), r, downTestConfig(), "")
	if err != nil || !up {
		t.Fatalf("expected (true, nil), got (%v, %v)", up, err)
	}
	if len(r.Calls()) != 2 {
		t.Errorf("expected describe + update-kubeconfig, got %d calls", len(r.Calls()))
	}
}

func TestPrepareClusterAccess_NotFoundMeansGone(t *testing.T) {
	r := runx.NewFakeRunner()
	nf := runx.Result{ExitCode: 254, Stderr: "An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: c."}
	r.Expect(runx.Expectation{Times: 1, Match: isSub("describe-cluster"), Result: nf, Err: &runx.ExitError{Result: nf}})

	up, err := prepareClusterAccess(context.Background(), r, downTestConfig(), "")
	if err != nil || up {
		t.Fatalf("expected (false, nil), got (%v, %v)", up, err)
	}
}

func TestPrepareClusterAccess_OtherErrorsFailLoudly(t *testing.T) {
	r := runx.NewFakeRunner()
	bad := runx.Result{ExitCode: 255, Stderr: "Unable to locate credentials"}
	r.Expect(runx.Expectation{Times: 1, Match: isSub("describe-cluster"), Result: bad, Err: &runx.ExitError{Result: bad}})

	if _, err := prepareClusterAccess(context.Background(), r, downTestConfig(), ""); err == nil {
		t.Fatal("a credentials failure must not be treated as 'cluster gone'")
	}
}
