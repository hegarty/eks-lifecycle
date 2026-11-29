// Package lock implements a local, same-machine mutex for lifecycle
// operations: a PID file with liveness-based staleness detection.
//
// This explicitly does NOT coordinate across machines — it only prevents two
// `eks-lifecycle` processes on the same laptop from running an `up`/`down`
// against the same environment concurrently. A future cloud runner (Lambda/
// Step Functions/ECS) needs a real distributed lock — a DynamoDB conditional
// write keyed by environment name is the natural fit, reusing the same
// "fail fast on contention, never auto-steal" semantics — and would replace
// this package's role entirely rather than extend it; nothing in
// internal/orchestrator depends on *this* package directly, only on the
// Locker interface it satisfies, specifically so that swap is possible
// without touching orchestration logic.
package lock

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type Meta struct {
	PID       int       `json:"pid"`
	Hostname  string    `json:"hostname"`
	Operation string    `json:"operation"`
	StartedAt time.Time `json:"started_at"`
}

type Lock struct {
	path string
	file *os.File
}

// Path returns the file path backing a lock for the given environment name,
// under dir (callers default this to an XDG-state-style directory outside
// any git repo, e.g. ~/.local/state/eks-lifecycle).
func Path(dir, environment string) string {
	return filepath.Join(dir, environment+".lock")
}

// ErrHeld is returned when another live process holds the lock.
type ErrHeld struct {
	Path string
	By   Meta
}

func (e *ErrHeld) Error() string {
	if e.By.PID == 0 { // remote holder (e.g. the DynamoDB lock): no local PID
		return fmt.Sprintf("lock %s is held by %s, started %s running %q (if that run is dead and the lock isn't stale yet: eks-lifecycle unlock --force)",
			e.Path, e.By.Hostname, e.By.StartedAt.Format(time.RFC3339), e.By.Operation)
	}
	return fmt.Sprintf("lock %s is held by pid %d (%s) on %s, started %s running %q",
		e.Path, e.By.PID, processLabel(e.By.PID), e.By.Hostname, e.By.StartedAt.Format(time.RFC3339), e.By.Operation)
}

func processLabel(pid int) string {
	if isAlive(pid) {
		return "still running"
	}
	return "appears dead — a stale lock would normally be reclaimed automatically"
}

// Acquire creates path exclusively and writes meta into it. If the file
// already exists, it checks whether the recorded PID is still alive:
//   - alive: returns *ErrHeld — never auto-steal a live lock.
//   - not alive: the lock is stale (the prior process crashed or was killed
//     without releasing it); it's removed and acquisition retried once.
func Acquire(path string, meta Meta) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("creating lock directory: %w", err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if !os.IsExist(err) {
			return nil, fmt.Errorf("creating lock file %s: %w", path, err)
		}
		existing, readErr := readMeta(path)
		if readErr != nil {
			return nil, fmt.Errorf("lock file %s exists but could not be read: %w", path, readErr)
		}
		if isAlive(existing.PID) {
			return nil, &ErrHeld{Path: path, By: existing}
		}
		// Stale: the owning process is gone. Reclaim it.
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("removing stale lock %s: %w", path, err)
		}
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, fmt.Errorf("re-creating lock file %s after reclaiming a stale lock: %w", path, err)
		}
	}

	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(meta); err != nil {
		f.Close()
		os.Remove(path)
		return nil, fmt.Errorf("writing lock metadata: %w", err)
	}
	return &Lock{path: path, file: f}, nil
}

func (l *Lock) Release() error {
	if l == nil {
		return nil
	}
	if l.file != nil {
		l.file.Close()
	}
	if err := os.Remove(l.path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing lock file %s: %w", l.path, err)
	}
	return nil
}

func (l *Lock) Path() string { return l.path }

// Peek reports whether a lock file exists at path and, if so, its recorded
// metadata and whether that owning PID still looks alive — without
// acquiring or modifying anything. Used by `status`/`doctor` to report lock
// state read-only.
func Peek(path string) (meta Meta, held bool, err error) {
	meta, err = readMeta(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Meta{}, false, nil
		}
		return Meta{}, false, err
	}
	return meta, isAlive(meta.PID), nil
}

func readMeta(path string) (Meta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return Meta{}, err
	}
	return m, nil
}

// isAlive reports whether pid refers to a still-running process on this
// machine. Signal 0 performs no action but still validates the target.
func isAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}
