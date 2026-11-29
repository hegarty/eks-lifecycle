package runx

import (
	"bytes"
	"io"
	"sync"
)

// outputMu serialises whole-line writes to the shared terminal across every
// PrefixWriter, so lines from concurrently running steps never interleave
// mid-line.
var outputMu sync.Mutex

// PrefixWriter buffers partial output and writes it to dst one complete
// line at a time, each prefixed. Safe for concurrent use.
type PrefixWriter struct {
	mu     sync.Mutex
	dst    io.Writer
	prefix []byte
	buf    bytes.Buffer
}

func NewPrefixWriter(dst io.Writer, prefix string) *PrefixWriter {
	return &PrefixWriter{dst: dst, prefix: []byte(prefix)}
}

func (p *PrefixWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buf.Write(b)
	for {
		line, err := p.buf.ReadBytes('\n')
		if err != nil {
			// Incomplete line: keep it for the next Write/Flush.
			p.buf.Reset()
			p.buf.Write(line)
			break
		}
		p.emit(line)
	}
	return len(b), nil
}

// Flush writes any trailing partial line.
func (p *PrefixWriter) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.buf.Len() > 0 {
		line := append(p.buf.Bytes(), '\n')
		p.buf.Reset()
		p.emit(line)
	}
}

func (p *PrefixWriter) emit(line []byte) {
	outputMu.Lock()
	defer outputMu.Unlock()
	_, _ = p.dst.Write(append(append([]byte(nil), p.prefix...), line...))
}
