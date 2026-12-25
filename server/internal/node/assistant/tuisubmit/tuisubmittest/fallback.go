package tuisubmittest

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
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

func CheckPrintFallback(t *testing.T, unavailableJournal bool, tuiFallbackSubtype string, spec []byte, run func([]string, io.Reader, io.Writer, io.Writer) int) {
	t.Helper()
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

func CheckStoppedWrite(t *testing.T, j *tuisubmit.InputJournal, write func(io.WriteCloser) error) {
	t.Helper()
	var buf bytes.Buffer
	if err := write(orderWriter{&buf}); err != nil {
		t.Fatal(err)
	}
	if _, send, err := j.StageLine(buf.Bytes(), "", tuisubmit.InputPane{}, false); send || !errors.Is(err, tuisubmit.ErrInputStopped) {
		t.Fatalf("late write sent=%v err=%v", send, err)
	}
	_, out, err := j.Recover(t.Context())
	if err != nil || len(out) != 1 || out[0].State != devicewire.ModelInputCancelled {
		t.Fatalf("missing cancellation: %v %v", out, err)
	}
}

type orderWriter struct{ *bytes.Buffer }

func (orderWriter) Close() error { return nil }
