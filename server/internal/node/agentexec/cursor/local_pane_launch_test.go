package cursor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type launchRecordStub struct {
	at   time.Time
	pane string
	cwd  string
}

func (r launchRecordStub) StartedAt() time.Time { return r.at }
func (r launchRecordStub) Pane() string         { return r.pane }
func (r launchRecordStub) Cwd() string          { return r.cwd }

// A fresh NoteLaunch is the authoritative launch fact for guessing the conversation. It must work without any
// session record and must outrank an older persisted start: an old same-title conversation started before this
// launch cannot be mistaken for the new one.
func TestPaneSessionIDPrefersNotedLaunchOverOlderRecord(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".cursor")
	now := time.Now()
	oldID := "11111111-1111-4111-8111-111111111111"
	newID := "22222222-2222-4222-8222-222222222222"
	writeTestPaneChat(t, root, cwd, oldID, "Same Title", now.Add(-2*time.Hour))
	writeTestPaneChat(t, root, cwd, newID, "Same Title", now)
	t.Setenv("PERSONA_CURSOR_HOME", "")

	local := &Local{}
	a := host.Agent{Agent: cursorAgent, PaneID: "w1:p1", Title: "Same Title", Cwd: cwd}
	local.NoteLaunch(a.PaneID, cwd, now.Add(-LaunchSlack))

	if got := local.PaneSessionID(home, a, "", nil); got != IDPrefix+newID {
		t.Fatalf("records == nil: PaneSessionID = %q, want the conversation created after NoteLaunch %q", got, newID)
	}

	// The first guess is cached for a few seconds; clear it to exercise the record-precedence decision again.
	local.panes.clearGuess(a.PaneID)
	older := launchRecordStub{at: now.Add(-time.Hour), pane: "", cwd: cwd}
	records := func(string) (LaunchRecord, bool) { return older, true }
	if got := local.PaneSessionID(home, a, "", records); got != IDPrefix+newID {
		t.Fatalf("older session record: PaneSessionID = %q, want NoteLaunch to select %q (not %q)", got, newID, oldID)
	}

	native, _, ok := local.PaneLink(home, IDPrefix+newID, a, records)
	if !ok || native != newID {
		t.Fatalf("PaneLink = %q, %v; want %q", native, ok, newID)
	}
}
