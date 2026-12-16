package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
)

// benchSpoolEntries are spoolMost hook events of about 2 KB each: a full spool (about 1 MiB).
func benchSpoolEntries() []byte {
	var out []byte
	for range 500 {
		in, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "session_id": reportSession, "tool_name": "Read",
			"cwd": "/work/project", "tool_response": strings.Repeat("x", 1900)})
		e := hooks.NewEntry(newUUID(), time.Now(), "hook", sockRequest{Kind: "hook", Input: in})
		line, _ := json.Marshal(e)
		out = append(append(out, line...), '\n')
	}
	return out
}

// A connection replaying a full spool.
func BenchmarkSpoolReplay(b *testing.B) {
	entries := benchSpoolEntries()
	var file []byte
	for _, e := range entries {
		line, _ := json.Marshal(e)
		file = append(append(file, line...), '\n')
	}
	n, _ := testNode(b)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{}
	newReplayHub(b, n)
	for b.Loop() {
		b.StopTimer()
		path := filepath.Join(b.TempDir(), hooks.SpoolFile)
		if err := os.WriteFile(path, file, 0o600); err != nil {
			b.Fatal(err)
		}
		sp := hooks.OpenSpool(path)
		n.replayed, n.stateReady, n.ahead = make(chan struct{}), make(chan struct{}), hooks.ReplayAhead{}
		close(n.stateReady)
		b.StartTimer()
		n.replaySpool(context.Background(), sp)
		if left := sp.Load(); len(left) != 0 {
			b.Fatalf("%d left", len(left))
		}
	}
}
