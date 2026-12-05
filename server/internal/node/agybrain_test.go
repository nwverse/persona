package node

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// withAgyBrainOpen stands in for the agy processes' open brain directories (agypresence.go, #23231).
func withAgyBrainOpen(t *testing.T, open map[string][]int, ok bool) {
	t.Helper()
	old := agyBrainOpen
	agyBrainOpen = func(context.Context) (map[string][]int, bool) { return open, ok }
	t.Cleanup(func() { agyBrainOpen = old })
}

// An agy that opened a conversation whose lock another process held keeps none, only that conversation's brain
// directory: it is still the one it has open. A presence lock is the current one whenever there is one.
func TestAgyPresenceConversationWithoutLock(t *testing.T) {
	root := "/Users/me/.gemini/antigravity-cli"
	brain := func(id string) string { return filepath.Join(root, "brain", id) }
	for _, c := range []struct {
		name  string
		files []string
		want  string
	}{
		{"only its brain directory", []string{filepath.Join(root, "presence"), brain(agyTestID), filepath.Join(brain(agyTestID), ".system_generated")}, agyTestID},
		{"a file in it", []string{filepath.Join(brain(agyTestID), ".user_uploaded", "a.jpg")}, agyTestID},
		{"two brain directories", []string{brain(agyTestID), brain(agyOtherTestID)}, ""},
		{"the lock wins over brain directories", []string{brain(agyOtherTestID), filepath.Join(root, "presence", agyTestID+".lock"), brain(agyTestID)}, agyTestID},
		{"brain root only", []string{filepath.Join(root, "brain")}, ""},
	} {
		if got := agyPresenceConversation(c.files); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A conversation whose lock is missing or free is open while an agy outside the node has its brain directory open,
// and taken for open when the agy processes cannot be read: never free for the companion's own agy acp.
func TestAgyPresenceProbeBrain(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "presence", agyTestID+".lock")
	withAgyBrainOpen(t, map[string][]int{agyOtherTestID: {7}}, true)
	if got := agyPresenceLockProbe(lock); got != agyLockMissing {
		t.Fatalf("another conversation open: %v, want missing", got)
	}
	withAgyBrainOpen(t, map[string][]int{agyTestID: {7}}, true)
	if got := agyPresenceLockProbe(lock); got != agyLockHeld {
		t.Fatalf("brain directory open: %v, want held", got)
	}
	withAgyBrainOpen(t, nil, false)
	if got := agyPresenceLockProbe(lock); got != agyLockHeld {
		t.Fatalf("processes unreadable: %v, want held", got)
	}
	agyBrainSweep = agyBrainCache{}
	t.Cleanup(func() { agyBrainSweep = agyBrainCache{} })
	withAgyBrainOpen(t, map[string][]int{agyTestID: {7}}, true)
	other := filepath.Join(dir, "presence", agyOtherTestID+".lock")
	if got := agyPresenceLockSweep([]string{lock, other}); got[0] != agyLockHeld || got[1] != agyLockMissing {
		t.Fatalf("sweep: %v", got)
	}
}

// The agy processes the node started (the companion's agy acp under it) open brain directories as well: only the
// others count, and a process gone while it was read is skipped.
func TestAgyBrainHolders(t *testing.T) {
	self := os.Getpid()
	oldProcs, oldFiles := agyListProcs, agyProcFiles
	t.Cleanup(func() { agyListProcs, agyProcFiles = oldProcs, oldFiles })
	agyListProcs = func(context.Context) (map[int]proc, error) {
		return map[int]proc{
			100: {ppid: 1, cmd: "agy"},     // a terminal's agy
			200: {ppid: self, cmd: "node"}, // the companion
			201: {ppid: 200, cmd: "agy"},   // its agy acp
			300: {ppid: 1, cmd: "zsh"},
		}, nil
	}
	agyProcFiles = func(_ context.Context, pid int) ([]string, bool) {
		switch pid {
		case 100:
			return []string{"/a/brain/" + agyTestID, "/a/brain/" + agyOtherTestID + "/x"}, true
		case 201:
			t.Errorf("read the companion's agy acp")
		}
		return nil, false
	}
	open, ok := agyBrainHolders(t.Context())
	if !ok || len(open[agyTestID]) != 1 || open[agyTestID][0] != 100 || len(open[agyOtherTestID]) != 1 || len(open) != 2 {
		t.Fatalf("open %v ok %v", open, ok)
	}
	agyProcFiles = func(context.Context, int) ([]string, bool) { return nil, false } // 100 is alive: cannot tell
	if _, ok := agyBrainHolders(t.Context()); ok && alive(100) {
		t.Fatal("an unreadable live agy read as nothing open")
	}
}

// agyTerminalNode is a node whose companion lists agyTestID and would fail any call that reached it (no peer), with
// agy's data in a directory of its own where no presence lock exists.
func agyTerminalNode(t *testing.T) (*Node, string) {
	t.Helper()
	n, _, _ := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	row := "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	companion.ready, companion.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: row, Agent: agyAgent, Status: proto.StatusIdle}})
	return n, row
}

// agy 1.5.24 with no lock on a conversation a terminal has open: a message is refused with the way to reach it, and
// never goes to the companion's agy acp, which would fork it (#23231).
func TestAgyTerminalWithoutLockRefusesNotForks(t *testing.T) {
	n, row := agyTerminalNode(t)
	withAgyBrainOpen(t, map[string][]int{agyTestID: {5555}}, true)
	for _, method := range []string{"session.send", proto.MethodSessionSendUnseen, "session.interrupt"} {
		_, err := request(t, n, method, map[string]any{"session_id": row, "text": "hi", "client_msg_id": "c-" + method})
		if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
			t.Fatalf("%s: %v, want %s", method, err, codeAgyInTerminal)
		}
	}
}

// The same agy, started through persona-node agy, takes the message in its one conversation; a second agy with the
// conversation open as well leaves it refused, since which one shows it cannot be told.
func TestAgyTerminalWithoutLockTakesTheMessage(t *testing.T) {
	n, row := agyTerminalNode(t)
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK) // pid 4242 has agyTestID open, with a token
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "从手机来的", "client_msg_id": "c1"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := calls(); len(got) != 1 || got[0].path != agyLSService+"SendUserCascadeMessage" {
		t.Fatalf("the language server was asked %+v", got)
	}
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242, 5555}}, true)
	_, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "again", "client_msg_id": "c2"})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("two agy with it open: %v", err)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("sent with two agy open: %+v", got)
	}
}

// A held message the manager sends again reaches a terminal agy with a token as the companion's rows answer it:
// unconfirmed when its line was not seen, never sent a second time.
func TestAgyOutsideSendUnseen(t *testing.T) {
	n, row := agyTerminalNode(t)
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK)
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
	_, err := request(t, n, proto.MethodSessionSendUnseen, map[string]any{"session_id": row, "text": "held", "client_msg_id": "h1"})
	if code, _ := refusalOf(t, err); code != proto.CodeEchoUnconfirmed {
		t.Fatalf("send_unseen: %v, want %s", err, proto.CodeEchoUnconfirmed)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("send_unseen sent %+v", got)
	}
}
