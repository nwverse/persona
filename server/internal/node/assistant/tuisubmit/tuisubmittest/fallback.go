package tuisubmittest

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Output synchronizes writes from the bridge and exec's output copy.
type Output struct {
	mu  sync.Mutex
	buf bytes.Buffer
	// Close the print-mode stdin only after its answer, not while startup may still fail.
	CloseAt string
	Closer  io.Closer
}

func (o *Output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.buf.Write(p)
	if o.Closer != nil && strings.Contains(o.buf.String(), o.CloseAt) {
		_ = o.Closer.Close()
		o.Closer = nil
	}
	return n, err
}

func (o *Output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func (o *Output) Len() int { return len(o.String()) }

func CheckPrintFallback(t *testing.T, unavailableJournal bool, tuiFallbackSubtype string, specFor func(string, string, string) []byte, run func([]string, io.Reader, io.Writer, io.Writer) int) {
	t.Helper()
	dir := t.TempDir()
	printer := filepath.Join(dir, "print")
	// claude -p stand-in: echoes each line back and exits 7 when stdin ends
	if err := os.WriteFile(printer, []byte("#!/bin/sh\nwhile IFS= read -r l; do printf 'got %s\\n' \"$l\"; done\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir) // no tmux
	var journal string
	if unavailableJournal {
		journal = filepath.Join(printer, "inputs.json") // The parent is a file.
	}
	spec := specFor(dir, printer, journal)
	in := string(spec) + "\n" + `{"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}` + "\n"
	r, w := io.Pipe()
	out, errb := Output{CloseAt: "got ", Closer: w}, Output{} // stdin stays open while the start fails, as the node's does
	defer time.AfterFunc(10*time.Second, func() { _ = w.Close() }).Stop()
	go func() { _, _ = io.WriteString(w, in) }()
	status := run(nil, r, &out, &errb)
	if status != 7 {
		t.Fatalf("status %d, stderr %s", status, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if unavailableJournal {
		if len(lines) != 3 || !strings.Contains(lines[0], "persona_input_recovery_warning") {
			t.Fatalf("expected one recovery warning before fallback: %q", lines)
		}
		lines = lines[1:]
	}
	if len(lines) != 2 || !strings.Contains(lines[0], tuiFallbackSubtype) || !strings.Contains(lines[0], "tmux is not installed") ||
		lines[1] != `got {"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}` {
		t.Fatalf("output:\n%s", out.String())
	}
	if !strings.Contains(errb.String(), "running claude -p instead") {
		t.Fatalf("stderr: %s", errb.String())
	}
}
