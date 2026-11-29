package history

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAppendReadAll_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")

	recs := []Record{
		{Timestamp: time.Now(), Operation: "up", NodeID: "networking/vpc", Status: Started},
		{Timestamp: time.Now(), Operation: "up", NodeID: "networking/vpc", Status: Succeeded},
		{Timestamp: time.Now(), Operation: "up", NodeID: "networking/nat", Status: Started},
	}
	for _, r := range recs {
		if err := Append(path, r); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	got, err := ReadAll(path)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(got) != len(recs) {
		t.Fatalf("expected %d records, got %d", len(recs), len(got))
	}
}

func TestReadAll_MissingFileIsEmptyNotError(t *testing.T) {
	got, err := ReadAll(filepath.Join(t.TempDir(), "does-not-exist.jsonl"))
	if err != nil {
		t.Fatalf("expected no error for a missing history file, got %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty history, got %v", got)
	}
}

func TestLastStatus_ReturnsMostRecentPerNode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	_ = Append(path, Record{NodeID: "networking/vpc", Status: Started})
	_ = Append(path, Record{NodeID: "networking/vpc", Status: Succeeded})
	_ = Append(path, Record{NodeID: "networking/nat", Status: Interrupted})

	last, err := LastStatus(path)
	if err != nil {
		t.Fatalf("LastStatus: %v", err)
	}
	if last["networking/vpc"].Status != Succeeded {
		t.Errorf("expected vpc's last status to be succeeded, got %v", last["networking/vpc"].Status)
	}
	if last["networking/nat"].Status != Interrupted {
		t.Errorf("expected nat's last status to be interrupted, got %v", last["networking/nat"].Status)
	}
}
