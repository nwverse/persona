package sessionops_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyAgent    = "agy"
	cursorAgent = "cursor"
)

type workFixture struct {
	host.Host
	termflow.View
	termflow.Announcer
	lost         termflow.LostPrompts
	panes        panes.PaneBook
	agent        func(int, string) any
	submissions  atomic.Int32
	screen, home string
}

func newWorkFirstFixture(t *testing.T, kind string, agent func(int, string) any) *workFixture {
	t.Helper()
	return &workFixture{agent: agent, screen: agyIdleScreen, home: t.TempDir()}
}

func (x *workFixture) Prompt(context.Context, host.PaneRef, string) error {
	x.submissions.Add(1)
	return nil
}

func (x *workFixture) PaneHost(pane string) (host.Host, host.PaneRef, error) {
	return paneHost{x}, host.ParsePane(pane), nil
}

type paneHost struct{ *workFixture }

func (p paneHost) Agent(context.Context, host.PaneRef) (*host.Agent, error) {
	a := p.agent(int(p.submissions.Load()), p.home)
	if err, ok := a.(error); ok {
		return nil, err
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	var reply struct{ Agent herdr.Agent }
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, err
	}
	row := classic.FromHerdrAgent("", reply.Agent)
	return &row, nil
}

func (x *workFixture) Agent(string) (host.Agent, bool) { return host.Agent{}, false }

func (x *workFixture) ReadPane(context.Context, string, string, int) (string, error) {
	return x.screen, nil
}

func (x *workFixture) Reported(a host.Agent) bool {
	return x.panes.View().AgyReported(panebind.PaneRow(a)).Agreed() != ""
}

func (x *workFixture) Ineligible(context.Context, string) bool { return x.Rejected(x.screen) }

func (*workFixture) Rejected(s string) bool { return panebind.EligibilityFailed(s) }

func (*workFixture) Refused(bool) string { return "ineligible" }

func (*workFixture) PrepareRetry(context.Context, string, string) string { return "" }

func (*workFixture) NotifySessions() {}

func (x *workFixture) start(t *testing.T, kind string) string {
	t.Helper()
	input := termflow.NewInput(termflow.NewPaneIO(nil, x), nil, sessionexec.NewDirectory(), switchflow.Flow{}, &x.lost, nil, 0)
	var driver termflow.FirstReport
	if kind == agyAgent {
		driver = x
	}
	var wait sync.WaitGroup
	first := termflow.NewWorkFirst(input, driver, x, &wait, t.Context(), 150*time.Millisecond, 10*time.Millisecond)
	id := kind + "-w1-p2"
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := first.Send(ctx, "w1:p2", id, kind, agyFirstMessage); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the start waited %s for the check; it answers first", took)
	}
	wait.Wait()
	return id
}

func agentOf(kind, session, status, pane, tab, ws, cwd, title string) map[string]any {
	a := map[string]any{"agent": kind, "agent_status": status, "pane_id": pane, "tab_id": tab, "workspace_id": ws,
		"cwd": cwd, "terminal_title_stripped": title, "terminal_title": title}
	if session != "" {
		a["agent_session"] = map[string]any{"kind": "id", "value": session}
	}
	return a
}

func agentWithStatus(kind, status string) func(int, string) any {
	return func(_ int, home string) any {
		return map[string]any{"agent": agentOf(kind, "", status, "w1:p2", "w1:t2", "w1", home, kind)}
	}
}

// agy took nothing and its box is empty: the first message is typed again, and taken then.
func TestWorkAgentFirstMessageTypedAgainWhenDropped(t *testing.T) {
	for _, kind := range []string{agyAgent, cursorAgent} {
		t.Run(kind, func(t *testing.T) {
			x := newWorkFirstFixture(t, kind, func(submissions int, home string) any {
				status := proto.StatusIdle
				if submissions >= 2 {
					status = proto.StatusWorking
				}
				return map[string]any{"agent": agentOf(kind, "", status, "w1:p2", "w1:t2", "w1", home, kind)}
			})
			id := x.start(t, kind)
			if got := x.submissions.Load(); got != 2 {
				t.Errorf("submitted %d times, want 2 (the dropped one and once more)", got)
			}
			if p, ok := x.lost.Get(id); ok {
				t.Errorf("listed as lost after it was taken: %q", p.Reason())
			}
		})
	}
}

// Taken on the first try (herdr says working, or herdr's Antigravity integration reports the conversation, which its
// hook does only after a submission): never typed again.
func TestWorkAgentFirstMessageTakenIsNotTypedAgain(t *testing.T) {
	conversation := func(submissions int, home string) any {
		a := agentOf(agyAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, agyAgent)
		if submissions >= 1 {
			a["agent_session"] = map[string]any{"source": "herdr:antigravity_cli", "agent": agyAgent, "kind": "id",
				"value": "0b6f6f5e-3c55-4a43-9a52-1f3b2c9d7e10"}
		}
		return map[string]any{"agent": a}
	}
	afterFirst := func(status string) func(int, string) any {
		return func(submissions int, home string) any {
			if submissions >= 1 {
				return agentWithStatus(agyAgent, status)(submissions, home)
			}
			return agentWithStatus(agyAgent, proto.StatusIdle)(submissions, home)
		}
	}
	for name, agent := range map[string]func(int, string) any{
		"working":                 afterFirst(proto.StatusWorking),
		"blocked":                 afterFirst(proto.StatusBlocked),
		"done":                    afterFirst(proto.StatusDone),
		"conversation reported":   conversation,
		"left the pane meanwhile": func(submissions int, home string) any { return leftAfterFirst(submissions, home) },
	} {
		t.Run(name, func(t *testing.T) {
			x := newWorkFirstFixture(t, agyAgent, agent)
			id := x.start(t, agyAgent)
			if got := x.submissions.Load(); got != 1 {
				t.Errorf("submitted %d times, want 1", got)
			}
			if p, ok := x.lost.Get(id); ok {
				t.Errorf("listed as lost: %q", p.Reason())
			}
		})
	}
}

// leftAfterFirst is an agy that exits once its first message was submitted: herdr no longer finds an agent there.
func leftAfterFirst(submissions int, home string) any {
	if submissions >= 1 {
		return host.ErrNoAgent
	}
	return agentWithStatus(agyAgent, proto.StatusIdle)(submissions, home)
}

// Not taken, but the screen shows the message (still in the box, wrapped in its border) or agy's chip for a long
// paste: typing it again would add a second copy to that draft. The session is listed as needing the user instead.
func TestWorkAgentFirstMessageOnScreenIsNotTypedAgain(t *testing.T) {
	for name, screen := range map[string]string{
		"in the box, wrapped": " Antigravity CLI\n╭──────────────────────────────╮\n│ > Review the build script and │\n│ list what breaks on Windows.  │\n╰──────────────────────────────╯\n ? for shortcuts\n",
		"paste chip":          " Antigravity CLI\n╭──────────────────────────────╮\n│ > [Pasted text #1 +12 lines]  │\n╰──────────────────────────────╯\n ? for shortcuts\n",
	} {
		t.Run(name, func(t *testing.T) {
			x := newWorkFirstFixture(t, agyAgent, agentWithStatus(agyAgent, proto.StatusIdle))
			x.screen = screen
			id := x.start(t, agyAgent)
			if got := x.submissions.Load(); got != 1 {
				t.Errorf("submitted %d times, want 1", got)
			}
			if p, ok := x.lost.Get(id); !ok || p.Reason() != termflow.LostTimeout {
				t.Errorf("lost reason %q (listed %v), want %q", p.Reason(), ok, termflow.LostTimeout)
			}
		})
	}
}

// herdr cannot say agy is idle (unknown): nothing proves the message was dropped, so it is not typed again.
func TestWorkAgentFirstMessageUnknownStatusIsNotTypedAgain(t *testing.T) {
	x := newWorkFirstFixture(t, agyAgent, func(submissions int, home string) any {
		if submissions >= 1 {
			return agentWithStatus(agyAgent, proto.StatusUnknown)(submissions, home)
		}
		return agentWithStatus(agyAgent, proto.StatusIdle)(submissions, home)
	})
	id := x.start(t, agyAgent)
	if got := x.submissions.Load(); got != 1 {
		t.Errorf("submitted %d times, want 1", got)
	}
	if p, ok := x.lost.Get(id); !ok || p.Reason() != termflow.LostTimeout {
		t.Errorf("lost reason %q (listed %v), want %q", p.Reason(), ok, termflow.LostTimeout)
	}
}

const agyIdleScreen = " Antigravity CLI\n╭──────────────────────────────────────╮\n│ >                                    │\n╰──────────────────────────────────────╯\n ? for shortcuts\n"
const agyFirstMessage = "Review the build script and list what breaks on Windows."
