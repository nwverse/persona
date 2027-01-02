package classic

import (
	"testing"

	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
)

// A stdio node stops, as it ends, the herdr server it started itself when nothing is open in it (#10114); a server
// with a pane, or one it did not start, is left running.
func TestStopUnusedHerdr(t *testing.T) {
	for _, tc := range []struct {
		name    string
		started bool
		panes   []any
		stop    bool
	}{
		{"own and empty", true, []any{}, true},
		{"own with a pane", true, []any{map[string]any{"pane_id": "w1:p1"}}, false},
		{"not started here", false, []any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			f.reply("pane.list", map[string]any{"panes": tc.panes})
			f.reply("server.stop", map[string]any{"type": "ok"})
			var server termherdr.Starter
			if tc.started {
				server.SetStartedSocket(f.sock)
			}
			server.StopUnused(t.Context(), t.Logf)
			if got := len(f.trace("server.stop")); (got == 1) != tc.stop {
				t.Fatalf("server.stop calls = %d, want stop %v (trace %q)", got, tc.stop, f.trace())
			}
			if tc.stop && server.StartedSocket() != "" {
				t.Errorf("still recorded as started: %q", server.StartedSocket())
			}
		})
	}
}

// A server that does not answer is left alone.
func TestStopUnusedHerdrLeavesSilentServer(t *testing.T) {
	var server termherdr.Starter
	server.SetStartedSocket("/tmp/persona-no-such-herdr.sock")
	server.StopUnused(t.Context(), t.Logf)
	if server.StartedSocket() == "" {
		t.Fatal("forgot a server it could not check")
	}
}
