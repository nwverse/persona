package panebind

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

type stubDirectHost struct {
	kind string
	pids map[string][]int
	err  error
}

func (h stubDirectHost) Kind() string                                             { return h.kind }
func (h stubDirectHost) Version(context.Context) string                           { return "" }
func (h stubDirectHost) Snapshot(context.Context) (*host.Layout, error)           { return nil, nil }
func (h stubDirectHost) Agents(context.Context) ([]host.Agent, error)             { return nil, nil }
func (h stubDirectHost) Agent(context.Context, host.PaneRef) (*host.Agent, error) { return nil, nil }
func (h stubDirectHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "", nil
}
func (h stubDirectHost) SendText(context.Context, host.PaneRef, string) error    { return nil }
func (h stubDirectHost) SendKeys(context.Context, host.PaneRef, ...string) error { return nil }
func (h stubDirectHost) Prompt(context.Context, host.PaneRef, string) error      { return nil }
func (h stubDirectHost) PaneEnv() string                                         { return "" }
func (h stubDirectHost) PaneProcesses(_ context.Context, ref host.PaneRef) ([]int, error) {
	if h.err != nil {
		return nil, h.err
	}
	return h.pids[ref.String()], nil
}

func TestReportedConversationTakesOnlyKnownReporters(t *testing.T) {
	const conversation = "aaaaaaaa-1111-4222-8333-444444444444"
	row := func(change func(*host.Agent)) host.Agent {
		a := host.Agent{Agent: "agy", PaneID: "w1:p1",
			AgentSession: &host.AgentSession{Source: "herdr:antigravity_cli", Agent: "agy", Kind: "id", Value: conversation}}
		change(&a)
		return a
	}
	good := row(func(*host.Agent) {})
	presence := row(func(a *host.Agent) { a.AgentSession.Source = PresenceSource })
	if ReportedConversation(good) != conversation || ReportedConversation(presence) != conversation {
		t.Fatal("a known reporter was not taken")
	}
	claude := row(func(a *host.Agent) { a.Agent = "claude" })
	for name, a := range map[string]host.Agent{
		"another source":      row(func(a *host.Agent) { a.AgentSession.Source = "custom:persona" }),
		"another agent":       claude,
		"another agent's own": row(func(a *host.Agent) { a.AgentSession.Agent = "claude" }),
		"another kind":        row(func(a *host.Agent) { a.AgentSession.Kind = "path" }),
		"upper case":          row(func(a *host.Agent) { a.AgentSession.Value = "AAAAAAAA-1111-4222-8333-444444444444" }),
		"no session":          row(func(a *host.Agent) { a.AgentSession = nil }),
	} {
		if got := ReportedConversation(a); got != "" {
			t.Errorf("%s: taken as %q", name, got)
		}
	}
	unnamed := host.Agent{Agent: "agy", PaneID: "w1:p2"}
	if got, want := PaneRows([]host.Agent{good, claude, unnamed}), []panes.AgyRow{panes.NewAgyRow("w1:p1", conversation), panes.NewAgyRow("w1:p2", "")}; !slices.Equal(got, want) {
		t.Errorf("rows %v, want %v", got, want)
	}
}

func TestDirectForeground(t *testing.T) {
	const (
		parentID = "11111111-2222-4333-8444-555555555555"
		subID    = "aaaaaaaa-2222-4333-8444-555555555555"
	)
	dir := "/agy"
	subLock := filepath.Join(dir, "presence", subID+".lock")

	lockHeld := func(p string) LockState {
		if p == subLock {
			return LockHeld
		}
		return LockMissing
	}
	lockFree := func(string) LockState { return LockFree }

	// 1. Missing or free lock always returns false without probing pane processes.
	var hostCalls int
	countingHost := func(pane string) (host.Host, host.PaneRef, error) {
		hostCalls++
		return stubDirectHost{kind: host.Herdr}, host.ParsePane(pane), nil
	}
	if DirectForeground("w1:p1", dir, subID, panes.View{}, lockFree, true, countingHost, nil) {
		t.Fatal("LockFree unexpectedly returned true")
	}
	if DirectForeground("w1:p1", dir, parentID, panes.View{}, lockHeld, true, countingHost, nil) {
		t.Fatal("LockMissing unexpectedly returned true")
	}
	if hostCalls != 0 {
		t.Fatalf("expected 0 host calls when lock not held, got %d", hostCalls)
	}

	// 2. Two-pane isolation on herdr: w1:p1 PID holds subID, w1:p2 PID holds parentID.
	herdrH := stubDirectHost{kind: host.Herdr, pids: map[string][]int{"w1:p1": {101}, "w1:p2": {202}}}
	paneHost := func(pane string) (host.Host, host.PaneRef, error) { return herdrH, host.ParsePane(pane), nil }
	presenceOf := func(_ context.Context, pid int) string {
		if pid == 101 {
			return subID
		}
		if pid == 202 {
			return parentID
		}
		return ""
	}
	if !DirectForeground("w1:p1", dir, subID, panes.View{}, lockHeld, true, paneHost, presenceOf) {
		t.Fatal("w1:p1 holding subID lock = false, want true")
	}
	if !DirectForeground("w1:p1", dir, strings.ToUpper(subID), panes.View{}, lockHeld, true, paneHost, presenceOf) {
		t.Fatal("case-folded subID on w1:p1 = false, want true")
	}
	if DirectForeground("w1:p2", dir, subID, panes.View{}, lockHeld, true, paneHost, presenceOf) {
		t.Fatal("w1:p2 holding parentID must not treat subID as its own foreground")
	}

	// 3. PaneProcesses error or empty PID list on a process-capable host fails closed.
	errHost := func(pane string) (host.Host, host.PaneRef, error) {
		return stubDirectHost{kind: host.Herdr, err: errors.New("boom")}, host.ParsePane(pane), nil
	}
	if DirectForeground("w1:p1", dir, subID, panes.View{}, lockHeld, true, errHost, presenceOf) {
		t.Fatal("PaneProcesses error must fail closed")
	}
	emptyHost := func(pane string) (host.Host, host.PaneRef, error) {
		return stubDirectHost{kind: host.Herdr}, host.ParsePane(pane), nil
	}
	if DirectForeground("w1:p1", dir, subID, panes.View{}, lockHeld, true, emptyHost, presenceOf) {
		t.Fatal("empty PID list on herdr must fail closed")
	}

	// 4. Tmux / Botmux fall back to the verified kernel FLOCK without PaneProcesses.
	tmuxHost := func(pane string) (host.Host, host.PaneRef, error) {
		return stubDirectHost{kind: host.Tmux}, host.ParsePane(pane), nil
	}
	if !DirectForeground("tmux:%1", dir, subID, panes.View{}, lockHeld, true, tmuxHost, presenceOf) {
		t.Fatal("tmux with LockHeld = false, want true")
	}

	// 5. PresenceSource already reported in PaneBook.View short-circuits PaneProcesses (both match and mismatch).
	book := panes.SeededForTest(nil, map[string]host.Agent{
		"agy-w1-p1": {Agent: "agy", PaneID: "w1:p1", AgentSession: &host.AgentSession{Source: PresenceSource, Agent: "agy", Kind: "id", Value: subID}},
		"agy-w1-p2": {Agent: "agy", PaneID: "w1:p2", AgentSession: &host.AgentSession{Source: PresenceSource, Agent: "agy", Kind: "id", Value: parentID}},
	}, nil)
	if !DirectForeground("w1:p1", dir, subID, book.View(), lockHeld, true, countingHost, nil) {
		t.Fatal("PresenceSource match = false, want true")
	}
	if DirectForeground("w1:p2", dir, subID, book.View(), lockHeld, true, countingHost, nil) {
		t.Fatal("PresenceSource mismatch = true, want false")
	}
	if hostCalls != 0 {
		t.Fatalf("PresenceSource short-circuit should not query paneHost, got %d calls", hostCalls)
	}
}
