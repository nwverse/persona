package reclaim

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type tailReader struct {
	host.Host
	read func(host.PaneRef, host.ReadOpts) (string, error)
}

func (h tailReader) Read(_ context.Context, pane host.PaneRef, opts host.ReadOpts) (string, error) {
	return h.read(pane, opts)
}

func TestSaveTerminalTailRetriesFailedRead(t *testing.T) {
	root := t.TempDir()
	pane := host.ParsePane("w1:p1")
	const tail = "saved on retry\n% "
	readErr := errors.New("scrollback unavailable")
	reads := 0
	h := tailReader{read: func(got host.PaneRef, opts host.ReadOpts) (string, error) {
		if got != pane || opts != (host.ReadOpts{Source: "recent", Lines: 24}) {
			t.Fatalf("unexpected tail request for %v: %+v", got, opts)
		}
		reads++
		if reads == 1 {
			return "partial output", readErr
		}
		return tail, nil
	}}
	var saved string
	write := func(path string, data io.Reader) error {
		if reads != 2 || saved != "" || filepath.Dir(path) != filepath.Join(root, "finished-terminal-tails") {
			t.Fatalf("unexpected write to %q after %d reads", path, reads)
		}
		saved = path
		content, err := io.ReadAll(data)
		if err != nil {
			return err
		}
		return os.WriteFile(path, content, 0600)
	}
	if err := SaveTerminalTail(t.Context(), h, pane, "session", root, write); !errors.Is(err, readErr) {
		t.Fatalf("got %v, want the scrollback error", err)
	}
	if err := SaveTerminalTail(t.Context(), h, pane, "session", root, write); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(saved); err != nil || string(got) != tail {
		t.Fatalf("saved tail = %q, %v", got, err)
	}
}

func TestFinishedTerminalGracePeriod(t *testing.T) {
	for v, want := range map[string]time.Duration{"": DefaultTerminalGrace, "45m": 45 * time.Minute, "off": 0, "0": 0, "nonsense": DefaultTerminalGrace, "-1s": DefaultTerminalGrace} {
		d, err := TerminalGrace(v)
		if d != want || (err != nil) != (v == "nonsense" || v == "-1s") {
			t.Errorf("%q: grace = %s (%v), want %s", v, d, err, want)
		}
	}
}
