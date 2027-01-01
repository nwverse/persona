package node

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/startfile"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyIdleScreen is an agy at rest with an empty input box: what a start that lost its first message left (#11345).
const agyIdleScreen = " Antigravity CLI\n╭──────────────────────────────────────╮\n│ >                                    │\n╰──────────────────────────────────────╯\n ? for shortcuts\n"

const agyFirstMessage = "Review the build script and list what breaks on Windows."

// withWorkFirstWaits shortens how long a work agent's first message is watched. Call it before herdrNode, so the
// node's cleanup (which waits for the check) runs before the waits are restored.
func withWorkFirstWaits(t *testing.T, wait time.Duration) {
	t.Helper()
	oldWait, oldPoll := workFirstWait, workFirstPoll
	workFirstWait, workFirstPoll = wait, 10*time.Millisecond
	t.Cleanup(func() { workFirstWait, workFirstPoll = oldWait, oldPoll })
}

// workFirstFixture starts an agy in a fake herdr whose agent.get answers status(submissions so far): a submission is
// an agent.prompt, or on Windows the Enter after the paste (hostherdr.go).
type workFirstFixture struct {
	n           *Node
	f           *fakeHerdr
	home        string
	submissions atomic.Int32
}

func newWorkFirstFixture(t *testing.T, kind string, agent func(submissions int, home string) any) *workFirstFixture {
	t.Helper()
	withWorkFirstWaits(t, 150*time.Millisecond)
	x := &workFirstFixture{}
	x.n, x.f, x.home = herdrNode(t)
	x.f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	x.f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	x.f.reply("agent.prompt", map[string]any{})
	x.f.setScreen("w1:p2", agyIdleScreen)
	x.f.handle("agent.get", func(map[string]any) any { return agent(int(x.submissions.Load()), x.home) })
	_, program, _ := workAgent(kind)
	x.f.after(func(c herdrCall) {
		switch {
		// The start line: the command itself, or (a PowerShell pane on Windows) the line that runs its start file.
		case c.Method == "pane.send_input" && (strings.Contains(c.String(), program) || strings.Contains(c.String(), startfile.StartScriptPrefix)):
			x.f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf(kind, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", x.home, kind)}, nil))
		case c.Method == "agent.prompt",
			c.Method == "pane.send_keys" && slices.ContainsFunc(keysOf(c), func(k string) bool { return strings.EqualFold(k, "enter") }):
			x.submissions.Add(1)
		}
	})
	return x
}

// start runs the start and waits for its first-message check to finish; it answers the session's id.
func (x *workFirstFixture) start(t *testing.T, kind string) string {
	t.Helper()
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := x.n.startWorkAgent(ctx, x.n.hosts.Get(host.Herdr).(*herdrHost), x.home, kind, kind, "", "", "", agyFirstMessage, "w1", "")
	if err != nil {
		t.Fatalf("start: %v\nherdr calls:\n%s", err, strings.Join(x.f.trace(), "\n"))
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the start waited %s for the check; it answers first", took)
	}
	x.n.firstWait.Wait()
	return s.SessionID
}

func agentWithStatus(kind, status string) func(int, string) any {
	return func(_ int, home string) any {
		return map[string]any{"agent": agentOf(kind, "", status, "w1:p2", "w1:t2", "w1", home, kind)}
	}
}

// agy never takes it: typed termflow.FirstPromptTries times in all, then the session needs the user, and sessions.list says
// so instead of idle. A message sent to it afterwards clears that.
func TestWorkAgentFirstMessageGivesUpAfterTries(t *testing.T) {
	x := newWorkFirstFixture(t, agyAgent, agentWithStatus(agyAgent, proto.StatusIdle))
	id := x.start(t, agyAgent)
	if got := x.submissions.Load(); got != termflow.FirstPromptTries {
		t.Errorf("submitted %d times, want %d", got, termflow.FirstPromptTries)
	}
	want := fmt.Sprintf(termflow.LostTries, termflow.FirstPromptTries)
	if p, ok := x.n.lostFirst.Get(id); !ok || p.Reason() != want {
		t.Fatalf("lost reason %q (listed %v), want %q", p.Reason(), ok, want)
	}
	x.f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf(agyAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", x.home, agyAgent)}, nil))
	var row *proto.Session
	for _, s := range listSessions(t, x.n) {
		if s.SessionID == id {
			row = &s
		}
	}
	if row == nil || row.Status != proto.StatusBlocked || row.AttentionReason != want {
		t.Fatalf("listed as %+v, want blocked with %q", row, want)
	}
	stubAgyNativePrompt(t, x.n, x.f, "w1:p2", agyTestID)
	if _, err := request(t, x.n, "session.send", map[string]any{"session_id": id, "text": "Please start on the task above."}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if p, ok := x.n.lostFirst.Get(id); ok {
		t.Errorf("still listed as lost after a message went in: %q", p.Reason())
	}
}

// A start notice that appears after agyTrustFolder returned is dismissed with Esc before confirmWorkFirst retries
// the dropped first message (#11345).
func TestWorkAgentFirstRetryDismissesLateAgyNotice(t *testing.T) {
	withAgyTrustWait(t, 2*time.Second)
	var dismissed atomic.Bool
	x := newWorkFirstFixture(t, agyAgent, func(submissions int, home string) any {
		status := proto.StatusIdle
		if submissions >= 2 && dismissed.Load() {
			status = proto.StatusWorking
		}
		return agentWithStatus(agyAgent, status)(submissions, home)
	})
	x.f.after(func(c herdrCall) {
		switch c.Method {
		case "agent.prompt":
			if x.submissions.Load() == 1 && !dismissed.Load() {
				// Late announcement arrives after the initial prompt was dropped.
				x.f.setScreen("w1:p2", agyNoticeScreen)
			}
		case "pane.send_keys":
			if slices.Contains(keysOf(c), "escape") {
				dismissed.Store(true)
				x.f.setScreen("w1:p2", agyIdleScreen)
			}
		}
	})
	id := x.start(t, agyAgent)
	if !dismissed.Load() {
		t.Fatal("late start notice was not dismissed before retry")
	}
	if got := x.submissions.Load(); got != 2 {
		t.Errorf("submitted %d times, want 2", got)
	}
	if p, ok := x.n.lostFirst.Get(id); ok {
		t.Errorf("listed as lost after retry: %q", p.Reason())
	}
}

// A trust dialog that appears after agyTrustFolder timed out is answered before confirmWorkFirst retries the dropped
// first message (#11345).
func TestWorkAgentFirstRetryAnswersLateAgyTrustDialog(t *testing.T) {
	withAgyTrustWait(t, 2*time.Second)
	var trusted atomic.Bool
	var prompts atomic.Int32
	x := newWorkFirstFixture(t, agyAgent, func(_ int, home string) any {
		status := proto.StatusIdle
		if prompts.Load() >= 2 && trusted.Load() {
			status = proto.StatusWorking
		}
		return agentWithStatus(agyAgent, status)(0, home)
	})
	x.f.after(func(c herdrCall) {
		switch c.Method {
		case "agent.prompt":
			if prompts.Add(1) == 1 && !trusted.Load() {
				x.f.setScreen("w1:p2", agyTrustScreen)
			}
		case "pane.send_keys":
			if isEnter(c) {
				trusted.Store(true)
				x.f.setScreen("w1:p2", agyIdleScreen)
			}
		}
	})
	id := x.start(t, agyAgent)
	if !trusted.Load() {
		t.Fatal("late trust dialog was not answered before retry")
	}
	if got := prompts.Load(); got != 2 {
		t.Errorf("prompted %d times, want 2", got)
	}
	if p, ok := x.n.lostFirst.Get(id); ok {
		t.Errorf("listed as lost after retry: %q", p.Reason())
	}
}

// confirmWorkFirst treats herdr-core's host.ErrDialogOpen the same way as classic herdr's host.ErrAgentBlocked on
// background retries (termflow.LostDialog), while workAgentFirst keeps initial-prompt failures non-refusal so a start that
// already created a terminal is not recorded as a 409/failed receipt that could spawn a duplicate terminal on retry.
func TestWorkAgentFirstRecognizesDialogOpen(t *testing.T) {
	t.Run("initial prompt blocked stays non-refusal", func(t *testing.T) {
		n, _, hc, _ := hcNode(t)
		hc.setTerminals(hcTerminal("t13", "antigravity", "blocked", 5151, "agy", hcCwd, "", "", ""))
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		err := n.workOpening(agyAgent).Send(context.Background(), "herdr-core:t13", "agy-herdr-core-t13", agyAgent, agyFirstMessage)
		if err == nil || refusalCode(err) != "" {
			t.Fatalf("workAgentFirst(blocked) = %v (code %q), want non-refusal error", err, refusalCode(err))
		}
	})

	t.Run("retry blocked returns lostWorkDialog when delivery is unconfirmed", func(t *testing.T) {
		withWorkFirstWaits(t, 40*time.Millisecond)
		n, _, hc, _ := hcNode(t)
		hc.setTerminals(hcTerminal("t13", "antigravity", "idle", 5151, "agy", hcCwd, "", "", ""))
		hc.setScreen("t13", agyIdleScreen)
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{"blocked"} })
		why := n.workOpening(agyAgent).Confirm(context.Background(), "herdr-core:t13", agyAgent, agyFirstMessage)
		if why != termflow.LostWorkDialog() {
			t.Fatalf("confirmWorkFirst blocked on herdr-core = %q, want %q", why, termflow.LostWorkDialog())
		}
	})

	t.Run("retry blocked with unsubmitted draft visible keeps warning", func(t *testing.T) {
		withWorkFirstWaits(t, 40*time.Millisecond)
		n, _, hc, _ := hcNode(t)
		hc.setTerminals(hcTerminal("t13", "antigravity", "idle", 5151, "agy", hcCwd, "", "", ""))
		hc.setScreen("t13", agyIdleScreen)
		hc.handle("terminal.send", func(map[string]any) any {
			// A visible prompt or paste chip may still be an unsubmitted draft, so keep the Needs You warning.
			hc.setScreen("t13", "│ > [Pasted text #1 +12 lines] │\nAllow command?\n")
			return hcFail{"blocked"}
		})
		if why := n.workOpening(agyAgent).Confirm(context.Background(), "herdr-core:t13", agyAgent, agyFirstMessage); why != termflow.LostWorkDialog() {
			t.Fatalf("confirmWorkFirst blocked with draft visible = %q, want %q", why, termflow.LostWorkDialog())
		}
	})

	t.Run("retry blocked with reported agy conversation counts as taken", func(t *testing.T) {
		withWorkFirstWaits(t, 40*time.Millisecond)
		n, _, hc, _ := hcNode(t)
		hc.setTerminals(hcTerminal("t13", "antigravity", "idle", 5151, "agy", hcCwd, "", "", ""))
		hc.setScreen("t13", agyIdleScreen)
		hc.handle("terminal.send", func(map[string]any) any {
			seedAgyReport(n, "herdr-core:t13", panes.NewAgyReport(agyTestID, "", "PreInvocation", time.Now()))
			return hcFail{"blocked"}
		})
		if why := n.workOpening(agyAgent).Confirm(context.Background(), "herdr-core:t13", agyAgent, agyFirstMessage); why != "" {
			t.Fatalf("confirmWorkFirst blocked with reported agy conversation = %q, want empty (taken)", why)
		}
	})
}

// herdr reports a new Cursor (unknown) before its input box is up, and a message typed then stays in the box: the
// start types the first message only once herdr calls Cursor idle.
func TestCursorFirstMessageWaitsForItsInputBox(t *testing.T) {
	var gets, getsAtPrompt atomic.Int32
	x := newWorkFirstFixture(t, cursorAgent, func(submissions int, home string) any {
		status := proto.StatusUnknown
		switch {
		case submissions >= 1:
			status = proto.StatusWorking
		case gets.Add(1) > 4:
			status = proto.StatusIdle
		}
		return map[string]any{"agent": agentOf(cursorAgent, "", status, "w1:p2", "w1:t2", "w1", home, cursorAgent)}
	})
	x.f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" {
			getsAtPrompt.Store(gets.Load())
		}
	})
	id := x.start(t, cursorAgent)
	if got := getsAtPrompt.Load(); got <= 4 {
		t.Errorf("typed after %d looks, while herdr still said unknown", got)
	}
	if got := x.submissions.Load(); got != 1 {
		t.Errorf("submitted %d times, want 1", got)
	}
	if p, ok := x.n.lostFirst.Get(id); ok {
		t.Errorf("listed as lost: %q", p.Reason())
	}
}

// A Cursor herdr never calls anything but unknown: the first message is typed anyway once cursorReadyWait is over.
func TestCursorFirstMessageTypedAfterTheReadyWait(t *testing.T) {
	old := cursorReadyWait
	cursorReadyWait = 50 * time.Millisecond
	t.Cleanup(func() { cursorReadyWait = old })
	x := newWorkFirstFixture(t, cursorAgent, func(submissions int, home string) any {
		status := proto.StatusUnknown
		if submissions >= 1 {
			status = proto.StatusWorking
		}
		return map[string]any{"agent": agentOf(cursorAgent, "", status, "w1:p2", "w1:t2", "w1", home, cursorAgent)}
	})
	x.start(t, cursorAgent)
	if got := x.submissions.Load(); got != 1 {
		t.Errorf("submitted %d times, want 1", got)
	}
}
