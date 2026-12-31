package node

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/proto"
)

// worktreeShell is a herdr pane entry for the first shell of a worktree the assistant made for an Agent.
func worktreeShell(pane, tab, ws, cwd string) map[string]any {
	return map[string]any{"pane_id": pane, "tab_id": tab, "workspace_id": ws, "cwd": cwd,
		"tokens": map[string]any{reclaim.WorktreeToken: "1"}}
}

// Only the assistant's worktree.create (for_agent) marks the first shell; the user's New worktree marks nothing.
func TestMarkWorktreeShellOnlyForAgents(t *testing.T) {
	n, f, _ := herdrNode(t)
	h := n.hosts.Get(host.Herdr)
	created := &host.Created{SpaceID: "w5", SlotID: "w5:t1", Pane: host.PaneRef{Kind: host.Herdr, ID: "w5:p1"}}
	n.markWorktreeShell(context.Background(), h, created)
	if got := f.trace("pane.report_metadata"); len(got) != 0 {
		t.Fatalf("the user's worktree was marked: %q", got)
	}
	n.markWorktreeShell(withAgentWorktree(context.Background(), true), h, created)
	got := f.trace("pane.report_metadata")
	if len(got) != 1 || !strings.Contains(got[0], `"pane_id":"w5:p1"`) || !strings.Contains(got[0], reclaim.WorktreeToken) {
		t.Fatalf("report_metadata %q", got)
	}
}

// A task's Agent the hub stopped as task_completed keeps that stop cause when its finished terminal is closed, so the
// assistant can still resume it, in a new tab (the live check after #10111 stopped its Agent by hand, which records no
// cause).
func TestSupervisorResumeAfterFinishedTerminalClosed(t *testing.T) {
	n, f, cwd := keptAgent(t)
	n.state.Stopped(sidA, proto.StopTaskCompleted)
	f.after(func(c herdrCall) {
		if c.Method == "tab.close" || c.Method == "pane.close" {
			f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "proj", "cwd": cwd}}, nil, nil, nil))
		}
	})
	if got := rounds(t, n, time.Now(), 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
		t.Fatalf("closed %q", got)
	}
	// Run refreshes the inventory after the close, before the supervisor can resume.
	mustNoErr(t, n.refreshHosts(t.Context()))
	if c := n.stopCause(sidA); c != proto.StopTaskCompleted {
		t.Fatalf("stop cause after the close = %q", c)
	}
	if err := n.supervisorResumeAllowed(sidA, "", ""); err != nil {
		t.Fatalf("supervisor resume refused after the close: %v", err)
	}
	f.reset()
	f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "proj", "cwd": cwd}}, nil, nil, nil))
	zshInFront(f)
	n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond // the fake shell never runs claude
	_, _ = request(t, n, "session.start", map[string]any{"resume_session_id": sidA, "resume_automatic": true})
	if got := f.trace("tab.create", "workspace.create"); len(got) == 0 {
		t.Fatalf("the supervisor's resume opened no new tab: %q", f.trace())
	}
	var typed string
	for _, c := range f.calls() {
		if c.Method == "pane.send_input" {
			typed += str(c.Params["text"])
		}
	}
	if !strings.Contains(typed, "--resume "+sidA) {
		t.Errorf("typed %q", typed)
	}
}

// An Agent's tab opening in its worktree's workspace closes the worktree's first shell at once: the workspace keeps
// only the Agent's tab, named for the task, not an empty "1" beside it until the Agent finishes. A shell the user
// opened there, or the first shell of another workspace, stays.
func TestAgentTabReplacesItsWorktreeShell(t *testing.T) {
	n, f, home := herdrNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		worktreeShell("w1:p1", "w1:t1", "w1", home), shellPane("w1:p3", "w1:t3", "w1", home, ""),
		worktreeShell("w4:p1", "w4:t1", "w4", home)}))
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	if _, err := n.newTab(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), home, "w1", "fix-login", ""); err != nil {
		t.Fatal(err)
	}
	if got := f.trace("tab.create"); len(got) != 1 || !strings.Contains(got[0], `"label":"fix-login"`) {
		t.Fatalf("the Agent's tab is named for its task: %q", got)
	}
	closed := strings.Join(f.trace("tab.close", "pane.close"), "\n")
	if !strings.Contains(closed, "w1:t1") && !strings.Contains(closed, "w1:p1") {
		t.Fatalf("the worktree's empty first shell stayed: %q", closed)
	}
	for _, kept := range []string{"w1:t2", "w1:p2", "w1:t3", "w1:p3", "w4:t1", "w4:p1"} {
		if strings.Contains(closed, `"`+kept+`"`) {
			t.Fatalf("closed %s: %q", kept, closed)
		}
	}
}
