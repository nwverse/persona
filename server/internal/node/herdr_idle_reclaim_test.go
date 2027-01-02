//go:build !node_shard || node_host

package node

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	"github.com/nwverse/persona/server/internal/proto"
)

// Regression tests for the idle herdr terminal reclaim gaps left after #18179: a background job behind the shell, a
// transient engine error, a lost persona_tab mark, a session that moved panes, a hub reconnect and a symlinked
// working directory. Everything runs against the fake herdr socket and an injected process table.

// withProcs makes the node's herdr host read procs instead of the machine's own process table.
func withProcs(t *testing.T, n *Node, procs map[int]proc) {
	t.Helper()
	hh, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok {
		t.Fatal("no herdr host")
	}
	hh.SetProcLister(hostProcListerFrom(procs))
}

// A finished Agent's terminal with a job still running behind its shell (a dev server started with &, a stopped
// editor) is never reclaimed, however long it sits; once the job ends, it is after a fresh grace period.
func TestFinishedTerminalKeepsBackgroundJob(t *testing.T) {
	n, f, cwd := keptAgent(t)
	const shell = 4200
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "% ")
	zshWithShellPID(f, shell)
	procs := map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "node"}}
	withProcs(t, n, procs)
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace, 3*testGrace)
	delete(procs, shell+1)
	staysOpen(t, n, f, t0, 4*testGrace, 5*testGrace-time.Second)
	if got := rounds(t, n, t0, 5*testGrace); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("after the job ended and the grace period closed %q", got[0])
	}
}

// When a session moved on to another pane, its old shell is reclaimed even while a client watches the session (in its
// new pane); the pane it runs in now is never touched.
func TestFinishedTerminalSessionMovedPanes(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil,
		[]any{claudeAgent(sidA, proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")},
		[]any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), claudePane(sidA, "w1:p2", "w1:t2", "w1", cwd)}))
	f.setScreen("w1:p1", "% ")
	listSessions(t, n)
	n.terms.Set(sidA, newTestStream(func() {}, nil))
	got := rounds(t, n, time.Now(), 0, testGrace)
	if !slices.Equal(got[1], []string{"w1:p1"}) {
		t.Fatalf("closed %q", got)
	}
	for _, c := range f.trace("pane.close", "tab.close") {
		if c == call("pane.close", map[string]any{"pane_id": "w1:p2"}) || c == call("tab.close", map[string]any{"tab_id": "w1:t2"}) {
			t.Fatalf("closed the pane the session runs in: %v", c)
		}
	}
}

// The same session moving to a new pane drops its binding to the old one, and a grant ends with the binding it was for.
func TestBindPaneDropsStaleBinding(t *testing.T) {
	n, _, _ := herdrNode(t)
	first, second := bindReadonlyReport(t, n, "w1:p1", sidA), bindReadonlyReport(t, n, "w1:p2", sidB)
	n.BindPaneSeen("w1:p1", sidA, time.Now)
	n.BindPaneSeen("w1:p2", sidB, time.Now)
	if reg := n.reportGrants.Make(); !reg.Has(first) || !reg.Has(second) {
		t.Fatal("a repeated hook ended the grant of an unchanged binding")
	}
	n.BindPaneSeen("w1:p3", sidA, time.Now)
	if n.panes.View().Session("w1:p1") != "" || n.panes.View().Session("w1:p3") != sidA || n.panes.View().Session("w1:p2") != sidB || n.reportGrants.Make().Has(first) || !n.reportGrants.Make().Has(second) {
		t.Fatalf("panes = %v", maps.Collect(n.panes.View().All()))
	}
	if n.BindPaneSeen("w1:p2", sidC, time.Now); n.reportGrants.Make().Has(second) {
		t.Fatal("the pane's next session left the previous one's grant")
	}
}

// A hub reconnect hands the grace clocks and marks to the next connection's Node: a reconnect never restarts a
// terminal's grace period, and what the new Node already knows wins.
func TestFinishedTerminalsSurviveReconnect(t *testing.T) {
	old, _, _ := keptAgent(t)
	since := time.Now().Add(-time.Hour)
	blocked := time.Now().Add(-40 * time.Minute)
	rounds(t, old, since, 0)
	if !old.terminals.Timed("w1:p1") {
		t.Fatal("clock never started")
	}
	old.blockedAt = map[string]time.Time{"w1:p2": blocked}
	old.reclaimer().Opened(nil, host.ParsePane("orca:t1"), sidA)
	old.terminals.MarkWorktree("w1:p4")
	old.terminals.Remember("w1:p5", "7", sidB)
	carry := &finishedCarry{}
	old.handOverFinishedTerminals(carry)

	next, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p9", "w1:t9", "w1", cwd, sidA)}))
	rounds(t, next, time.Now(), 0)
	next.reclaimer().Opened(nil, host.ParsePane("orca:t1"), sidB)
	next.adoptFinishedTerminals(carry)
	if !next.terminals.Timed("w1:p1") {
		t.Fatal("grace clock not carried")
	}
	if got := next.blockedAt["w1:p2"]; !got.Equal(blocked) {
		t.Fatalf("blockedAt clock reset on reconnect: %v want %v", got, blocked)
	}
	if !next.terminals.Timed("w1:p9") {
		t.Fatal("dropped the new Node's own clock")
	}
	if next.terminals.OpenedFor("orca:t1") != sidB {
		t.Fatalf("the carried record overrode the new Node's: %v", next.terminals.OpenedFor("orca:t1"))
	}
	if server, id := next.terminals.Pending("w1:p5"); !next.terminals.Worktree("w1:p4") || server != "7" || id != sidB {
		t.Fatalf("roots %v marks %v", next.terminals.Worktree("w1:p4"), server)
	}
	// Handed over once: a second Node gets nothing more.
	third, _ := testNode(t)
	third.adoptFinishedTerminals(carry)
	if server, _ := third.terminals.Pending("w1:p5"); third.terminals.Timed("w1:p1") || third.terminals.Timed("w1:p9") || server != "" {
		t.Fatal("carried twice")
	}
	third.adoptFinishedTerminals(nil)
	third.handOverFinishedTerminals(nil)
}

// Explicit Close after the Agent exited closes a pane whose directory is a symlinked spelling of the session's,
// but never a shell with a job behind it.
func TestExplicitCloseAfterExitSymlinkAndBackgroundJob(t *testing.T) {
	t.Run("symlinked cwd", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		link := filepath.Join(filepath.Dir(cwd), "proj-link")
		if err := os.Symlink(cwd, link); err != nil {
			t.Fatal(err)
		}
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: link, Pane: "w1:p1"})
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err != nil {
			t.Fatal(err)
		}
		if calls := f.trace("pane.close", "tab.close"); len(calls) != 1 {
			t.Fatalf("closed %v", calls)
		}
	})
	t.Run("different directory", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		other := mkdir(t, filepath.Join(filepath.Dir(cwd), "other"))
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: other, Pane: "w1:p1"})
		_, _ = request(t, n, "session.close", map[string]any{"session_id": sidA})
		closesNothing(t, f)
	})
	t.Run("background job", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		const shell = 4300
		zshWithShellPID(f, shell)
		withProcs(t, n, map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "python3"}})
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1"})
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err == nil {
			t.Fatal("Close of a shell with a background job succeeded")
		}
		closesNothing(t, f)
	})
}

// Archive and close of an Agent that already quit closes the shell it left and says so (retire after_exit), even
// when the node's last snapshot no longer listed that pane; a job behind the shell keeps it.
func TestRetireAfterExitReportsClosed(t *testing.T) {
	t.Run("closes", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1"})
		n.panes.AcceptLayout(n.panes.View().Epoch(), host.Herdr, 0, panes.NewLayout(nil, nil, nil, nil, time.Time{})) // the pane appeared after the last snapshot
		res, err := request(t, n, "session.retire", map[string]any{"session_id": sidA, "close_terminal": true, "after_exit": true})
		if err != nil || res["closed"] != true {
			t.Fatalf("retire = %v, %v", res, err)
		}
		if calls := f.trace("pane.close", "tab.close"); len(calls) != 1 {
			t.Fatalf("closed %v", calls)
		}
	})
	t.Run("keeps a busy shell", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		const shell = 4400
		zshWithShellPID(f, shell)
		withProcs(t, n, map[int]proc{shell: {ppid: 1, cmd: "zsh"}, shell + 1: {ppid: shell, cmd: "tail"}})
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1"})
		res, _ := request(t, n, "session.retire", map[string]any{"session_id": sidA, "close_terminal": true, "after_exit": true})
		if res["closed"] == true {
			t.Fatalf("retire closed a busy shell: %v", res)
		}
		closesNothing(t, f)
	})
}

// Persona-opened herdr panes are recorded as Persona's (a herdr restart may drop the persona_tab token); a pane
// adopted with Run Agent Here is not, so it is never taken for one later.
func TestStartRecordsPersonaTabOwnership(t *testing.T) {
	n, _, cwd := keptAgent(t)
	launch, ok := n.hosts.Get(host.Herdr).(host.Launcher)
	if !ok {
		t.Fatal("herdr is no launcher")
	}
	n.state.StartOtherAgent(sidB, n.ResolveAlias, startPlaceOf(t.Context(), launch, "w1:p7", sidB), "claude", cwd, "", "", false)
	if st, _ := recordtest.Get(n.state, sidB); !st.PersonaTab {
		t.Fatal("a pane Persona opened is not recorded as Persona's")
	}
	adopted := withAdoptedPane(t.Context(), &host.Created{}, nil)
	n.state.StartOtherAgent(sidC, n.ResolveAlias, startPlaceOf(adopted, launch, "w1:p8", sidC), "claude", cwd, "", "", false)
	if st, _ := recordtest.Get(n.state, sidC); st.PersonaTab {
		t.Fatal("an adopted pane is recorded as Persona's")
	}
}

// A start in a pane the user gave turns out to run a session known before: that one keeps its tab's mark and its task's
// workspace, which a look at the placeholder's record would not find.
func TestAStartKeepsThePlaceOfTheSessionItRuns(t *testing.T) {
	n, _, cwd := keptAgent(t)
	const pane, fallback = "w1:p8", "omp-w1-p8"
	recordtest.Put(n.state, sidC, recordtest.Row{Launcher: "omp", Cwd: cwd, Pane: pane, PersonaTab: true, TaskID: "task", WorkspaceID: "w1", WorkspaceLabel: "Task"})
	seedAlias(n, fallback, sidC, pane)
	ctx, space := startflow.WithSpace(withAdoptedPane(t.Context(), &host.Created{}, nil), "task", "", "Other")
	space.Adopt()
	place := startPlaceOf(ctx, n.hosts.Get(host.Herdr).(host.Launcher), pane, fallback)
	id := n.state.StartOtherAgent(fallback, n.ResolveAlias, place, "omp", cwd, "", "", false)
	if st, _ := recordtest.Get(n.state, sidC); id != sidC || !st.PersonaTab || st.WorkspaceID != "w1" || st.WorkspaceLabel != "Task" {
		t.Fatalf("%s: tab marked %v, workspace %q %q", id, st.PersonaTab, st.WorkspaceID, st.WorkspaceLabel)
	}
}
