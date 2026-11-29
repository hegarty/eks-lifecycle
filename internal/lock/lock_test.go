package lock

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquireRelease_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := Path(dir, "eks-prod")

	l, err := Acquire(p, Meta{PID: os.Getpid(), Hostname: "laptop", Operation: "up", StartedAt: time.Now()})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("expected lock file to exist: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected lock file to be removed after Release, stat err=%v", err)
	}
}

func TestAcquire_FailsWhileHeldByLiveProcess(t *testing.T) {
	dir := t.TempDir()
	p := Path(dir, "eks-prod")

	l1, err := Acquire(p, Meta{PID: os.Getpid(), Hostname: "laptop", Operation: "up", StartedAt: time.Now()})
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer l1.Release()

	_, err = Acquire(p, Meta{PID: os.Getpid(), Hostname: "laptop", Operation: "down", StartedAt: time.Now()})
	if err == nil {
		t.Fatal("expected second Acquire to fail while the first is live")
	}
	var held *ErrHeld
	if !errAsHeld(err, &held) {
		t.Fatalf("expected *ErrHeld, got %T: %v", err, err)
	}
}

func errAsHeld(err error, target **ErrHeld) bool {
	h, ok := err.(*ErrHeld)
	if ok {
		*target = h
	}
	return ok
}

func TestAcquire_ReclaimsStaleLock(t *testing.T) {
	dir := t.TempDir()
	p := Path(dir, "eks-prod")

	// A PID essentially guaranteed not to be alive right now.
	const deadPID = 999999

	l1, err := Acquire(p, Meta{PID: deadPID, Hostname: "laptop", Operation: "up", StartedAt: time.Now()})
	if err != nil {
		t.Fatalf("first Acquire (simulating a crashed process): %v", err)
	}
	l1.file.Close() // simulate the crash: the handle is gone, file remains

	l2, err := Acquire(p, Meta{PID: os.Getpid(), Hostname: "laptop", Operation: "resume", StartedAt: time.Now()})
	if err != nil {
		t.Fatalf("expected Acquire to reclaim a stale lock, got: %v", err)
	}
	defer l2.Release()
}

func TestPath_IsPerEnvironment(t *testing.T) {
	dir := t.TempDir()
	if Path(dir, "eks-prod") == Path(dir, "eks-staging") {
		t.Error("expected distinct lock paths per environment")
	}
	if filepath.Dir(Path(dir, "eks-prod")) != dir {
		t.Error("expected the lock file to live under the given dir")
	}
}
