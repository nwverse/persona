package codexdaemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/transcript"
)

type rewindHistory struct{ file *transcript.File }

func (h rewindHistory) Materialize(string) (*transcript.File, error) { return h.file, nil }
func (rewindHistory) Refresh(string, *transcript.File) error         { return nil }

// The entry test checks the visible card and late answers. The driver must
// discard the actual plan as soon as the native mutation succeeds, even if
// history verification subsequently fails.
func TestRewindKeepsPlanUntilRevertSucceeds(t *testing.T) {
	if _, err := codexhistory.SQLiteProgram(); err != nil {
		t.Skip("rewind requires sqlite3")
	}
	for _, tc := range []struct {
		name     string
		reject   int
		mismatch bool
	}{
		{"revert", 0, false},
		{"rollback", -32601, false},
		{"failed_revert_keeps_plan", -32000, false},
		{"post_revert_sync_error_dismisses_plan", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := remoteTestNode(t)
			f, c := connectRemoteFixture(t, r, r.defaultHome(), "one", remoteRaw)
			if err := r.Attach(t.Context(), remoteRaw); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "history.jsonl")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			pending, cancel := context.WithCancel(t.Context())
			defer cancel()
			plan := &remotePlan{turn: "planning", cancel: cancel}
			c.mu.Lock()
			th := c.threads[remoteRaw]
			th.plan = plan
			c.threads[remoteRaw] = th
			c.mu.Unlock()
			f.Mu.Lock()
			if tc.reject != 0 {
				f.Reject, f.RejectCode = "thread/revert", tc.reject
			}
			reverted := false
			f.Response = func(method string, _ map[string]any) (any, bool) {
				switch method {
				case "thread/turns/list":
					rows := []json.RawMessage{}
					if !reverted || tc.mismatch {
						rows = append(rows, json.RawMessage(`{"id":"planning","status":"completed","items":[{"type":"userMessage","id":"up","content":[{"type":"text","text":"plan this"}]}]}`))
					}
					return map[string]any{"data": rows}, true
				case "thread/revert", "thread/rollback":
					reverted = true
					return map[string]any{}, true
				}
				return nil, false
			}
			f.Mu.Unlock()
			_, err := r.Rewind(t.Context(), remoteRaw, NewRewindRequest("plan this", "", "", 1, nil), rewindHistory{transcript.NewFile(path)})
			failed := tc.reject == -32000
			if f.Count("thread/revert") != 1 || (err != nil) != (failed || tc.mismatch) {
				t.Fatalf("unexpected rewind result: %v", err)
			}
			got := threadOf(c, remoteRaw).plan
			if failed {
				if got != plan || pending.Err() != nil {
					t.Fatal("failed rewind cleared the pending plan")
				}
			} else if got != nil || pending.Err() == nil {
				t.Fatal("rewind retained the pending plan")
			}
		})
	}
}
