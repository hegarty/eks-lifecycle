package main

import (
	"os"
	"time"

	"github.com/hegarty/eks-lifecycle/internal/history"
	"github.com/hegarty/eks-lifecycle/internal/lock"
)

// fileLocker adapts internal/lock to orchestrator.Locker.
type fileLocker struct {
	path string
}

func (f fileLocker) Acquire(meta lock.Meta) (func() error, error) {
	meta.PID = os.Getpid()
	meta.Hostname = hostname()
	meta.StartedAt = time.Now()
	l, err := lock.Acquire(f.path, meta)
	if err != nil {
		return nil, err
	}
	return l.Release, nil
}

// fileHistory adapts internal/history to orchestrator.HistoryStore.
type fileHistory struct {
	path string
}

func (f fileHistory) Append(rec history.Record) error { return history.Append(f.path, rec) }
