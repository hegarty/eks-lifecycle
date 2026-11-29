// Package history records what this program's process has *attempted* to
// do, as a JSON-lines append-only log. This is explicitly NOT a source of
// truth about what infrastructure actually exists — Terraform state is — it
// exists only so `status`/`resume` have a hint about where an interrupted
// run left off, which they must then verify against real state before acting
// on it.
package history

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Status string

const (
	Started     Status = "started"
	Succeeded   Status = "succeeded"
	Failed      Status = "failed"
	Skipped     Status = "skipped"
	Interrupted Status = "interrupted"
)

type Record struct {
	Timestamp time.Time `json:"timestamp"`
	Operation string    `json:"operation"` // "up" | "down"
	NodeID    string    `json:"node_id"`
	Status    Status    `json:"status"`
	Detail    string    `json:"detail,omitempty"`
}

// Append adds one record to the log at path, creating it (and its parent
// directory) if necessary.
func Append(path string, rec Record) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating history directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("opening history file %s: %w", path, err)
	}
	defer f.Close()

	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encoding history record: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("writing history record: %w", err)
	}
	return nil
}

// ReadAll returns every record in the log, in file order. A missing file is
// treated as an empty, not-yet-started history, not an error.
func ReadAll(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("opening history file %s: %w", path, err)
	}
	defer f.Close()

	var out []Record
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("parsing history record: %w", err)
		}
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading history file %s: %w", path, err)
	}
	return out, nil
}

// LastStatus returns, for each node ID that appears at least once, its most
// recent record — a *hint* for `resume`, never treated as proof a resource
// still exists.
func LastStatus(path string) (map[string]Record, error) {
	records, err := ReadAll(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Record, len(records))
	for _, r := range records {
		out[r.NodeID] = r
	}
	return out, nil
}
