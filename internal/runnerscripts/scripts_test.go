// Package runnerscripts tests the pipeline stage scripts in infra/runner/scripts
// against fake `aws` and `kubectl` binaries, so their wait/verify logic is
// checked without a cluster. Each fake kubectl `get <kinds>` call returns the
// next scripted response for those kinds (the last one repeats).
package runnerscripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const scriptsDir = "../../infra/runner/scripts"

const fakeAWS = `#!/usr/bin/env bash
case "$1 $2" in
  "eks describe-cluster") echo ACTIVE ;;
  "ec2 describe-instances") echo 2 ;;
  "eks update-kubeconfig") ;;
  *) echo "fake aws: unexpected $*" >&2; exit 1 ;;
esac
`

// Responses live in $FAKE_DIR/<kinds>.<n>.(json|err); <kinds> is the get
// argument with commas as underscores. Missing n -> the highest n present.
const fakeKubectl = `#!/usr/bin/env bash
[ "$1" = get ] || { echo "fake kubectl: unexpected $*" >&2; exit 1; }
key=$(echo "$2" | tr ',' '_')
n=$(( $(cat "$FAKE_DIR/$key.count" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE_DIR/$key.count"
while [ "$n" -gt 0 ]; do
  if [ -f "$FAKE_DIR/$key.$n.json" ]; then cat "$FAKE_DIR/$key.$n.json"; exit 0; fi
  if [ -f "$FAKE_DIR/$key.$n.err" ]; then cat "$FAKE_DIR/$key.$n.err" >&2; exit 1; fi
  n=$((n - 1))
done
echo "fake kubectl: no response for $key" >&2; exit 1
`

const (
	kustomizations = "kustomizations.kustomize.toolkit.fluxcd.io"
	workloads      = "deploy_statefulset"
)

type fake struct {
	t   *testing.T
	dir string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"aws": fakeAWS, "kubectl": fakeKubectl} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &fake{t: t, dir: dir}
}

// respond scripts the n-th (1-based) response to `kubectl get <kinds>`,
// replacing any earlier one for that call.
func (f *fake) respond(kinds string, n int, body string) {
	f.t.Helper()
	_ = os.Remove(filepath.Join(f.dir, fmt.Sprintf("%s.%d.err", kinds, n)))
	if err := os.WriteFile(filepath.Join(f.dir, fmt.Sprintf("%s.%d.json", kinds, n)), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// fail makes the n-th call fail with msg on stderr.
func (f *fake) fail(kinds string, n int, msg string) {
	f.t.Helper()
	_ = os.Remove(filepath.Join(f.dir, fmt.Sprintf("%s.%d.json", kinds, n)))
	if err := os.WriteFile(filepath.Join(f.dir, fmt.Sprintf("%s.%d.err", kinds, n)), []byte(msg+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) run(script string, env map[string]string, args ...string) (string, error) {
	f.t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(scriptsDir, script)}, args...)...)
	cmd.Env = append(os.Environ(),
		"PATH="+filepath.Join(f.dir, "bin")+":"+os.Getenv("PATH"),
		"FAKE_DIR="+f.dir, "CLUSTER_NAME=eks-prod", "AWS_REGION=us-east-1",
		"VERIFY_POLL_SECONDS=0", "APPS_POLL_SECONDS=0",
	)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func items(objs ...string) string { return `{"items":[` + strings.Join(objs, ",") + `]}` }

func ks(name, ready, applied, attempted string) string {
	return fmt.Sprintf(`{"metadata":{"namespace":"flux-system","name":%q,"generation":1},
	  "status":{"observedGeneration":1,"lastAppliedRevision":%q,"lastAttemptedRevision":%q,
	  "conditions":[{"type":"Ready","status":%q,"reason":"R","message":"m"}]}}`, name, applied, attempted, ready)
}

func ds(name string, ready, desired int) string {
	return fmt.Sprintf(`{"metadata":{"namespace":"observability","name":%q},"status":{"numberReady":%d,"desiredNumberScheduled":%d}}`, name, ready, desired)
}

// healthyCluster scripts a fully settled cluster for verify-up.sh.
func healthyCluster(f *fake) {
	pvc := `{"status":{"phase":"Bound"},"spec":{"storageClassName":"ebs-static"}}`
	f.respond("pvc", 1, items(pvc, pvc))
	f.respond(workloads, 1, items(`{"kind":"Deployment","metadata":{"namespace":"a","name":"b"},"spec":{"replicas":1},"status":{"readyReplicas":1}}`))
	f.respond("daemonset", 1, items(ds("otel-agent", 2, 2)))
	f.respond(kustomizations, 1, items(ks("flux-system", "True", "main@sha1:a", "main@sha1:a")))
}

var settle = map[string]string{"EXPECTED_BOUND_PVCS": "2", "VERIFY_TIMEOUT_SECONDS": "30"}

func TestVerifyUp_WaitsForDaemonSetToSettle(t *testing.T) {
	f := newFake(t)
	healthyCluster(f)
	// The 2026-12-07 failure: a DaemonSet pod pinned to a node Karpenter is removing.
	f.respond("daemonset", 1, items(ds("otel-agent", 2, 3)))
	f.respond("daemonset", 2, items(ds("otel-agent", 2, 2)))
	out, err := f.run("verify-up.sh", settle)
	if err != nil {
		t.Fatalf("expected success after settling: %v\n%s", err, out)
	}
	for _, want := range []string{"waiting (0s): all DaemonSets ready (not ready: observability/otel-agent)", "PASS: all DaemonSets ready", "PASS: Flux Kustomizations Ready (1 found)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestVerifyUp_FailsAtDeadline(t *testing.T) {
	f := newFake(t)
	healthyCluster(f)
	f.respond("daemonset", 1, items(ds("otel-agent", 1, 2)))
	out, err := f.run("verify-up.sh", map[string]string{"EXPECTED_BOUND_PVCS": "2", "VERIFY_TIMEOUT_SECONDS": "0"})
	if err == nil || !strings.Contains(out, "FAIL: all DaemonSets ready (not ready: observability/otel-agent)") || !strings.Contains(out, "did not settle") {
		t.Fatalf("expected failure at the deadline: %v\n%s", err, out)
	}
}

func TestVerifyUp_UnreadableFluxIsAFailure(t *testing.T) {
	f := newFake(t)
	healthyCluster(f)
	f.fail(kustomizations, 1, `Error from server (Forbidden): kustomizations is forbidden`)
	out, err := f.run("verify-up.sh", map[string]string{"EXPECTED_BOUND_PVCS": "2", "VERIFY_TIMEOUT_SECONDS": "0"})
	if err == nil || !strings.Contains(out, "FAIL: Flux Kustomizations readable (Error from server (Forbidden)") {
		t.Fatalf("a forbidden read must fail, not pass: %v\n%s", err, out)
	}
}

func TestVerifyUp_NotReadyKustomizationFails(t *testing.T) {
	f := newFake(t)
	healthyCluster(f)
	f.respond(kustomizations, 1, items(ks("flux-system", "True", "a", "a"), ks("commerce-intel", "False", "a", "a")))
	out, err := f.run("verify-up.sh", map[string]string{"EXPECTED_BOUND_PVCS": "2", "VERIFY_TIMEOUT_SECONDS": "0"})
	if err == nil || !strings.Contains(out, "not ready: flux-system/commerce-intel") {
		t.Fatalf("expected the not-ready Kustomization to fail Verify: %v\n%s", err, out)
	}
}

func TestAppsUp_WaitsForChildKustomizations(t *testing.T) {
	f := newFake(t)
	// Poll 1: only the root, Ready. Poll 2: the root has created a child that
	// hasn't applied yet - must not pass on poll 1's "all Ready" alone.
	f.respond(kustomizations, 1, items(ks("flux-system", "True", "main@sha1:a", "main@sha1:a")))
	f.respond(kustomizations, 2, items(ks("flux-system", "True", "main@sha1:a", "main@sha1:a"), ks("commerce-intel", "Unknown", "", "main@sha1:a")))
	f.respond(kustomizations, 3, items(ks("flux-system", "True", "main@sha1:a", "main@sha1:a"), ks("commerce-intel", "True", "main@sha1:a", "main@sha1:a")))
	out, err := f.run("apps.sh", map[string]string{"APPS_WAIT_TIMEOUT_SECONDS": "30"}, "up")
	if err != nil {
		t.Fatalf("expected convergence: %v\n%s", err, out)
	}
	for _, want := range []string{"flux-system/commerce-intel: R m", "all 2 Flux Kustomizations applied and Ready", "flux-system/commerce-intel @ main@sha1:a"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(f.dir, kustomizations+".count")); strings.TrimSpace(string(b)) != "4" {
		t.Errorf("expected 4 polls (two consecutive all-Ready after the child appeared), got %s", b)
	}
}

func TestAppsUp_FailsOnUnappliedRevision(t *testing.T) {
	f := newFake(t)
	// Ready from the previous revision, but the new one failed to apply.
	f.respond(kustomizations, 1, items(ks("flux-system", "True", "main@sha1:old", "main@sha1:new")))
	out, err := f.run("apps.sh", map[string]string{"APPS_WAIT_TIMEOUT_SECONDS": "0"}, "up")
	if err == nil || !strings.Contains(out, "did not converge") || !strings.Contains(out, "flux-system/flux-system") {
		t.Fatalf("expected failure on an unapplied revision: %v\n%s", err, out)
	}
}

func TestAppsUp_FailureModes(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(*fake)
		want  string
	}{
		"forbidden": {func(f *fake) { f.fail(kustomizations, 1, "Error from server (Forbidden): nope") }, "cannot read Flux Kustomizations: Error from server (Forbidden)"},
		"no flux":   {func(f *fake) { f.respond(kustomizations, 1, items()) }, "no Flux Kustomizations found"},
		"stale observed": {func(f *fake) {
			f.respond(kustomizations, 1, strings.Replace(items(ks("x", "True", "a", "a")), `"observedGeneration":1`, `"observedGeneration":0`, 1))
		}, "flux-system/x"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			tc.setup(f)
			out, err := f.run("apps.sh", map[string]string{"APPS_WAIT_TIMEOUT_SECONDS": "0"}, "up")
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want failure mentioning %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestAppsDown_IsANoOpUntilAppsOwnLoadBalancers(t *testing.T) {
	out, err := newFake(t).run("apps.sh", nil, "down")
	if err != nil || !strings.Contains(out, "nothing to tear down") {
		t.Fatalf("%v\n%s", err, out)
	}
}
