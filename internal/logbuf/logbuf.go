// Package logbuf keeps the last log lines of the kilerstack process in memory,
// so the panel can show them (Logs > kilerstack). Docker does not hold them:
// kilerstack itself is not a container.
package logbuf

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
)

const maxLines = 2000

// Buffer is an io.Writer that remembers the last lines written to it.
type Buffer struct {
	mu      sync.Mutex
	lines   []string
	partial []byte
}

// Default is the buffer that cmd/kilerstack tees its logger into.
var Default = &Buffer{}

// Writer returns a writer that writes to stderr and to Default.
func Writer() io.Writer { return io.MultiWriter(os.Stderr, Default) }

// Write implements io.Writer. It never fails.
func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data := append(b.partial, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		b.lines = append(b.lines, string(data[:i]))
		data = data[i+1:]
	}
	b.partial = append([]byte(nil), data...)
	if n := len(b.lines); n > maxLines {
		b.lines = append([]string(nil), b.lines[n-maxLines:]...)
	}
	return len(p), nil
}

// Tail returns the last n lines.
func (b *Buffer) Tail(n int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n <= 0 || n > len(b.lines) {
		n = len(b.lines)
	}
	return append([]string(nil), b.lines[len(b.lines)-n:]...)
}

// String joins the last n lines.
func (b *Buffer) String(n int) string { return strings.Join(b.Tail(n), "\n") }
