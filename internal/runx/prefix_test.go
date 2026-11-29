package runx

import (
	"bytes"
	"testing"
)

func TestPrefixWriter_PrefixesWholeLinesAndFlushesPartial(t *testing.T) {
	var out bytes.Buffer
	w := NewPrefixWriter(&out, "[u] ")
	_, _ = w.Write([]byte("one\ntw"))
	_, _ = w.Write([]byte("o\nthree"))
	w.Flush()

	want := "[u] one\n[u] two\n[u] three\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}
