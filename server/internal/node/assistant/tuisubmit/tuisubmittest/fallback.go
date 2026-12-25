package tuisubmittest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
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

// CheckStopBeforeWrite sends a delayed owner message through a real node after Stop.
func CheckStopBeforeWrite(t *testing.T, id, path, dest string, cooldown bool, call func(string, []byte) error, notice func() string, write func(io.WriteCloser) error) {
	t.Helper()
	hub := time.Now().Add(5 * time.Second)
	raw, _ := json.Marshal(map[string]any{"session_id": id, "interactive": true, "hub_input_at": hub})
	if err := call("session.interrupt", raw); err != nil {
		t.Fatal(err)
	}
	send := func(msg string, at time.Time) {
		raw, _ := json.Marshal(map[string]any{"session_id": id, "text": msg, "client_msg_id": msg, "recover_owner_input": true, "claude_interactive": true, "hub_input_at": at})
		if err := call("session.send", raw); err != nil {
			t.Fatal(err)
		}
	}
	if cooldown {
		send("delayed", hub.Add(-time.Second))
		if data, err := os.ReadFile(dest); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected print input %s, error %v", data, err)
		}
		if notice() == "" {
			t.Fatal("missing non-delivery notice")
		}
		j, err := tuisubmit.OpenInputJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		lines, reports, err := j.Recover(t.Context())
		j.Close()
		if err != nil || len(lines) != 0 || len(reports) != 1 || reports[0].State != devicewire.ModelInputCancelled || reports[0].ClientMsgID != "delayed" {
			t.Fatalf("unexpected recovery %q %v %v", lines, reports, err)
		}
		send("fresh", hub.Add(time.Second))
		data, err := os.ReadFile(dest)
		if err != nil || !bytes.Contains(data, []byte("fresh")) || bytes.Contains(data, []byte("delayed")) {
			t.Fatalf("print input %q, error %v", data, err)
		}
		return
	}
	j, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	send("delayed", hub.Add(-time.Second))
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
