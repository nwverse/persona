package terminal

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stopping an agent and keeping its terminal (#4754, docs/integrations/engines.md "Agents run in a terminal"). An agent
// runs on top of a terminal: Persona quits the agent process of a finished task, an idle agent (hub tasks_close.go,
// tasks_idle.go) or a cancelled task's (supervise_leader.go), and its pane stays with the shell it was typed into in
// front, as when the agent exits by itself. Only the user closes a terminal (Close, Archive and close, a pane's
// close). The session id, its transcript and, in the node's state, the launcher, directory and model it ran with stay.
//
// session.stop quits any agent running in a pane of the machine's engine; with retire it first checks what
// session.retire always did: stopped (not working, not waiting), not starting, not an assistant conversation, not a
// session another tool owns. session.retire is what a hub before #4754 asks for a finished or idle agent: it now stops
// the agent the same way and keeps the pane too. Only "Archive and close", which the user pressed, still closes the
// terminal: session.retire with close_terminal (a node before #4754 closes it without being asked). A session without
// a terminal (another tool's, an engine that runs agents itself) is refused: no_terminal to session.stop, which the
// hub then closes as before, not_retirable to session.retire as it always was.

const (
	NotRetirable = "not_retirable"
	NoTerminal   = "no_terminal"
	NotStopped   = "not_stopped"
	// The manager's owner-activity grace period, also enforced at the node's stop boundary.
	StopInputIdle = 10 * time.Minute
)

type Starts interface{ Starting(string) bool }
type StopInventory interface {
	RefreshHostInventory(context.Context, bool, ...host.Host) error
	RefreshPaneStrict(context.Context, string) error
}

type StopSessions interface {
	TerminalAssistant(string, bool) bool
	SaveStopCause(context.Context, string, proto.StopCause, ...func(int64, proto.StopCause)) error
}

type Grants interface{ RevokeSession(string) }
type Reclaimer interface {
	CloseExited(context.Context, string, func() error) (bool, error)
	AfterExit(context.Context, string, record.View, func() error) (bool, error)
	ConfirmHerdrPaneGone(context.Context, string, string) error
	RefreshBeforeClose(context.Context, string) (bool, error)
	CloseLive(context.Context, string, host.Host, host.PaneRef, host.Agent, func() error) error
	ChangedPane() error
}

// StopTarget resolves companion and runtime ownership before taking a reservation.
type StopTarget interface {
	ResolveStopRuntime(context.Context, string) error
	ResolveStopID(string, bool) (string, error)
	AbsentVerdict(string, string) error
	CheckCompanion(string, string, bool) error
}

type Ownership interface {
	StopAddress(string) (valid, runtimeID, owned bool)
	ForeignTerminal(string) bool
	PendingStop(context.Context, string) error
}

type StopDriver interface {
	CloseOutsideClaudeCLI(context.Context, string) (bool, error)
	PrepareQuit(context.Context, string, string, bool) (string, int)
	SupportsRetire(string) bool
}

type ActivitySource interface {
	RetireDialogOpen(context.Context, string, host.Agent) bool
	AllowDialog(string) string
	CurrentSessionActivity(string, host.Agent) (int64, time.Time, bool)
}

// StopState reads the live host and the recorded ownership before a stop.
type StopState struct {
	starts    Starts
	source    StopInventory
	sessions  StopSessions
	state     *record.Store
	panes     *panes.PaneBook
	grants    Grants
	revisions interface{ Rev(string) int64 }
	connected bool
}

func NewStopState(starts Starts, source StopInventory, sessions StopSessions, state *record.Store, panes *panes.PaneBook, grants Grants, revisions interface{ Rev(string) int64 }, connected bool) StopState {
	return StopState{starts, source, sessions, state, panes, grants, revisions, connected}
}

type Stops struct {
	input     Input
	local     StopState
	reclaim   Reclaimer
	target    StopTarget
	ownership Ownership
	driver    StopDriver
	activity  ActivitySource
	engines   map[string]string
	rounds    int
	wait      time.Duration
}

func NewStops(input Input, state StopState, flow Reclaimer, target StopTarget, ownership Ownership, driver StopDriver, activity ActivitySource, engines map[string]string, rounds int, wait time.Duration) Stops {
	return Stops{input, state, flow, target, ownership, driver, activity, engines, rounds, wait}
}

func (n Stops) CheckAutomaticStop(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sessionexec.AdmissionFrom(ctx).Check(); err != nil {
		return err
	}
	if !n.input.directory.Input().Idle(id, StopInputIdle) {
		return sessionexec.Refusal(NotRetirable, "input is pending or was received within the last 10 minutes", nil)
	}
	return nil
}

// Stop quits session id's agent and keeps its pane (retire: only one that is still); stopped false (and no error)
// when it was not running.
func (n Stops) Stop(ctx context.Context, id string, retire bool, cause proto.StopCause, guarded bool) (stopped bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := n.target.ResolveStopRuntime(ctx, id); err != nil {
		return false, err
	}
	// An Antigravity companion row id agy-<conversation-uuid> resolves here first: to its one live pane
	// row, to an authoritative not_found for an orphaned conversation, or to a hard refusal. Every other
	// id comes back unchanged. Resolving before the recovery lock also serializes companion-id stops with
	// pane-row stops on the same row key.
	origID := id
	id, err = n.target.ResolveStopID(id, retire)
	if err != nil {
		return false, err
	}
	release := n.input.directory.Recovery().Take(id)
	defer release()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if guarded {
		if err := n.local.source.RefreshHostInventory(ctx, false); err != nil {
			return false, err
		}
	}
	if err := sessionexec.AdmissionFrom(ctx).Check(); err != nil {
		return false, err
	}
	unlock, a, ok, err := n.stoppable(ctx, id, retire)
	if err != nil {
		return false, err
	}
	if !ok {
		// The routed row went away between resolution and stoppable. For a companion uuid re-check raw
		// attribution: a refresh can have moved the conversation to another pane, and returning the
		// idempotent (false,nil) here would otherwise make the hub release that live conversation.
		if lerr := n.target.AbsentVerdict(origID, id); lerr != nil {
			return false, lerr
		}
		return false, nil
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if cause == proto.StopUser {
		if err := n.local.sessions.SaveStopCause(ctx, id, proto.StopUser); err != nil {
			return false, err
		}
		defer n.local.state.Stopped(id, cause)
		if n.local.connected {
			if ok, rerr := n.recheckStopPane(ctx, origID, id, a.PaneID, n.reclaim.ChangedPane); rerr != nil || !ok {
				return false, rerr
			}
		}
	}
	if err := n.target.CheckCompanion(origID, id, false); err != nil {
		return false, err
	}
	if cause != proto.StopUser {
		n.local.state.Stopped(id, proto.StopUnknown) // An unconfirmed/failed automatic stop never grants recovery.
	}
	before := sessionexec.AdmissionFrom(ctx).Check
	if guarded {
		before = func() error { return n.CheckAutomaticStop(ctx, id) }
	}
	stopped, err = n.Quit(ctx, id, a.PaneID, nil, before)
	if herdr.IsPaneNotFound(err) {
		if err := n.reclaim.ConfirmHerdrPaneGone(ctx, id, a.PaneID); err != nil {
			return false, err
		}
	} else if err != nil || !stopped {
		return stopped, err
	}
	if err := n.target.CheckCompanion(origID, id, true); err != nil {
		return false, err
	}
	if stopped {
		n.local.state.Stopped(id, cause)
	}
	n.local.grants.RevokeSession(id)
	return stopped, nil
}

// stoppable checks that session id's agent may be stopped now (retire: only a still one) and holds its typing lock
// (unlock releases it) when ok; ok false with no error when it is not running.
func (n Stops) stoppable(ctx context.Context, id string, retire bool) (unlock func(), a host.Agent, ok bool, err error) {
	no := func(code, why string) (func(), host.Agent, bool, error) {
		if retire {
			code = NotRetirable // what hubs before #4754 know
		}
		return nil, a, false, sessionexec.Refusal(code, why, nil)
	}
	valid, runtimeID, owned := n.ownership.StopAddress(id)
	if !valid {
		// session.stop and session.retire are dispatched before runtimeFor (node.go), so a live or known external
		// runtime session with a non-hex id (opencode-*, hermes-*, pi-*, paseo-*, etc.) must be refused here rather
		// than falling through to "not running" or "invalid session id".
		if owned {
			if n.local.sessions.TerminalAssistant(id, true) {
				return no(NotRetirable, "assistant conversations are not stopped")
			}
			return no(NoTerminal, "this session belongs to another tool")
		}
		// A runtime's session (agy-b-<conversation>, opencode-*, hermes-*, etc.) that no runtime lists any more
		// reaches here. Fail closed while a matching runtime is still starting or has connected without pushing
		// its initial runtime.sessions list yet; otherwise nothing runs it on this computer, so it is not running
		// (#16376). A pane's row of another work agent (cursor) is not this: it runs, and is refused as before;
		// so is an id of any other shape.
		if _, running := n.input.pane.view.Agent(id); !running && runtimeID {
			if n.local.sessions.TerminalAssistant(id, true) {
				return no(NotRetirable, "assistant conversations are not stopped")
			}
			if n.input.switches.UnderWay(id) {
				return no(NotRetirable, "still starting")
			}
			if n.local.starts.Starting(id) {
				return no(NotRetirable, "still starting")
			}
			return nil, a, false, n.ownership.PendingStop(ctx, id)
		}
		return nil, a, false, fmt.Errorf("invalid session id %q", id)
	}
	foreign := n.ownership.ForeignTerminal(id)
	switch {
	case n.local.sessions.TerminalAssistant(id, true):
		return no(NotRetirable, "assistant conversations are not stopped")
	case foreign || owned:
		return no(NoTerminal, "this session belongs to another tool")
	}
	if n.input.switches.UnderWay(id) {
		// Refused at once rather than after the lock below, which a message carrying out a launcher switch holds for
		// minutes: stopping the agent it starts then would leave the switch for nothing (sessionexec/switchflow/launcher.go).
		return no(NotRetirable, "still starting")
	}
	unlock = n.input.directory.Writes().Take(id) // not while a message is on its way in (a send may be resuming it right now)
	fail := func(code, why string) (func(), host.Agent, bool, error) {
		unlock()
		return no(code, why)
	}
	if n.local.starts.Starting(id) {
		return fail(NotRetirable, "still starting")
	}
	if a, ok = n.input.pane.view.Agent(id); !ok {
		unlock()
		return nil, a, false, nil
	}
	kind := host.ParsePane(a.PaneID).Kind
	if _, runtime := n.engines[kind]; runtime {
		return fail(NoTerminal, "this engine runs its agents without a terminal")
	}
	if n.input.pane.hosts.Get(kind) == nil {
		return fail(NoTerminal, "this session host is not available")
	}
	if retire {
		if a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked {
			return fail(NotRetirable, "the agent is "+a.AgentStatus)
		}
		if !n.driver.SupportsRetire(a.Agent) {
			return fail(NotRetirable, "cannot stop a "+a.Agent)
		}
	}
	return unlock, a, true, nil
}

// Saving a user stop can block. Re-read the host and the current binding
// before sending a key to a pane that may have acquired a different owner.
func (n Stops) recheckStopPane(ctx context.Context, original, id, pane string, changed func() error) (bool, error) {
	if err := n.local.source.RefreshPaneStrict(ctx, pane); err != nil {
		return false, err
	}
	current, live := n.input.pane.view.Agent(id)
	view := n.local.panes.View()
	switch sessionexec.ClassifyStopPaneRecheck(id, pane, live, current.PaneID, view.AgentIn(pane), view.Session(pane)) {
	case sessionexec.StopPaneConfirmed:
		return true, nil
	case sessionexec.StopPaneChanged:
		return false, changed()
	default:
		return false, n.target.AbsentVerdict(original, id)
	}
}
