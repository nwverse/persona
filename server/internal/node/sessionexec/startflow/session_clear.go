package startflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type VisitorCheck interface{ Visitor(string) bool }
type TabMarker interface {
	MarkTab(context.Context, host.Launcher, host.PaneRef, string)
}
type PaneOwners interface {
	AlsoOpenIn(string) []string
}
type ClearDrivers[E any] interface {
	ClearDriver(string) (ClearOwner[E], bool)
	OffLauncher(string) bool
	ClearExecution(string, record.View) E
	ForgetSettings(string)
}
type Observation interface {
	RefreshHost(context.Context, host.Host) error
	Agent(string) (host.Agent, bool)
	Logf(string, ...any)
}
type ListEvents interface{ NotifySessionsSoon() <-chan struct{} }

type Clear[E any] struct {
	state    *record.Store
	flags    VisitorCheck
	dir      *sessionexec.Directory
	starts   *State
	switches switchflow.Flow
	book     *switchflow.Book
	stops    termflow.Stops
	workSent *termflow.Sent
	owners   PaneOwners
	drivers  ClearDrivers[E]
	screen   Observation
	events   ListEvents
	folds    *hooks.FoldGrantTable
	tabs     TabMarker
}

func NewClear[E any](state *record.Store, flags VisitorCheck, dir *sessionexec.Directory, starts *State, switches switchflow.Flow, book *switchflow.Book, stops termflow.Stops, workSent *termflow.Sent, owners PaneOwners, drivers ClearDrivers[E], screen Observation, events ListEvents, folds *hooks.FoldGrantTable, tabs TabMarker) Clear[E] {
	return Clear[E]{state, flags, dir, starts, switches, book, stops, workSent, owners, drivers, screen, events, folds, tabs}
}

type ClearPlan[E any] struct {
	id, launcher, engine string
	execution            E
	previous             record.View
	before               *record.Snapshot
	settings             inputwire.ClearSettings
}

func (p *ClearPlan[E]) ID() string                         { return p.id }
func (p *ClearPlan[E]) Engine() string                     { return p.engine }
func (p *ClearPlan[E]) Launcher() string                   { return p.launcher }
func (p *ClearPlan[E]) Previous() record.View              { return p.previous }
func (p *ClearPlan[E]) Before() *record.Snapshot           { return p.before }
func (p *ClearPlan[E]) Execution() *E                      { return &p.execution }
func (p *ClearPlan[E]) Settings() *inputwire.ClearSettings { return &p.settings }

type ClearKey struct{}
type Replacement struct {
	id     string
	before *record.Snapshot
	title  string
}

func (r *Replacement) ID() string { return r.id }

// retryStartKey carries the credential of a same-id clear start and its rollback.
type retryStartKey struct{}

func RetryStartFrom(ctx context.Context) *record.RetryStart {
	r, _ := ctx.Value(retryStartKey{}).(*record.RetryStart)
	return r
}

// ClearedBy is what a start under ctx takes over from the conversation Clear Context replaces, nil for none.
func ClearedBy(ctx context.Context) *record.Cleared {
	p := ClearingSession(ctx)
	if p == nil {
		return nil
	}
	return p.before.Clear(p.title)
}

func ClearingSession(ctx context.Context) *Replacement {
	p, _ := ctx.Value(ClearKey{}).(*Replacement)
	return p
}

func ClearUnsupported(reason string) error {
	return sessionexec.Refusal(proto.CodeClearUnsupported, reason, nil)
}

// ClearOwner is what one terminal CLI answers for clearing its own conversation: whether it is busy, how its launch
// is planned and its composer checked, how its pane binding is released and its fresh or restored session started,
// and what its identity cleanup needs. The shared flow only orders these steps.
type ClearOwner[E any] interface {
	StillOpen(id string) error
	ClearBusy(id string, current host.Agent) bool
	PrepareClear(ctx context.Context, site switchflow.Site, p *ClearPlan[E]) error
	CheckComposer(ctx context.Context, site switchflow.Site, p *ClearPlan[E]) error
	ReleaseForClear(site switchflow.Site, p *ClearPlan[E]) string
	OpenEmpty(ctx context.Context, site switchflow.Site, p *ClearPlan[E]) (*proto.Session, error)
	RestoreClear(ctx context.Context, terminal *switchflow.Terminal, site switchflow.Site, p *ClearPlan[E]) error
	ClearOldIdentity(site switchflow.Site, p *ClearPlan[E], newID string)
	FinishSameID(site switchflow.Site, p *ClearPlan[E])
	WithdrawExclusions(site switchflow.Site, p *ClearPlan[E])
}

// clearSession replaces an idle terminal conversation in its own pane. The previous transcript stays available
// under its original identity. Once the quit starts, the restart and recovery have their own deadline.
func (n Clear[E]) Run(ctx context.Context, id, title string) (devicewire.SessionClearResult, error) {
	result := devicewire.SessionClearResult{}
	if id == "" {
		return result, ClearUnsupported("a terminal Agent session is required")
	}
	if route, ok := sessionexec.RouteFrom(ctx); ok && route.Kind != proto.SessionRouteTerminal {
		return result, ClearUnsupported("this session does not use a terminal that Persona can restart")
	}
	ctx, cancel := context.WithTimeout(ctx, switchflow.ProbeWait)
	defer cancel()
	if err := n.state.Loaded(ctx); err != nil {
		return result, err
	}
	if n.flags.Visitor(id) {
		return result, ClearUnsupported("visitor sessions cannot be cleared")
	}
	if n.switches.UnderWay(id) {
		return result, sessionexec.Refusal(proto.CodeClearBusy, "the agent is starting again", nil)
	}
	unlock, err := n.dir.InputTurn(ctx, id, n.starts, n.book)
	if err != nil {
		return result, err
	}
	defer unlock()
	site, err := n.switches.Site(ctx, id, true, ClearUnsupported)
	if err != nil {
		return result, err
	}
	engine := n.switches.EngineOf(site.Agent())
	owner, ok := n.drivers.ClearDriver(engine)
	if !ok {
		return result, ClearUnsupported(engine + " sessions cannot be cleared")
	}
	if err := n.checkClearIdle(ctx, id, site, owner); err != nil {
		return result, err
	}
	p, err := n.planClear(ctx, id, site, owner, title)
	if err != nil {
		return result, err
	}
	if err := owner.CheckComposer(ctx, site, p); err != nil {
		return result, err
	}
	if err := n.checkClearIdle(ctx, id, site, owner); err != nil {
		return result, err
	}
	row := proto.Session{SessionID: id, Agent: engine, Launcher: p.launcher, Cwd: p.settings.Cwd, PaneID: site.Agent().PaneID,
		TabID: site.Agent().TabID, WorkspaceID: site.Agent().WorkspaceID, Status: proto.StatusIdle, Starting: true, UpdatedAt: time.Now().UTC()}
	release, ok := n.switches.Occupy(id, row)
	if !ok {
		return result, sessionexec.Refusal(proto.CodeClearBusy, "the agent is starting again", nil)
	}
	defer release()
	n.events.NotifySessionsSoon()

	work, stop := context.WithTimeout(context.WithoutCancel(ctx), switchflow.Budget)
	defer stop()
	newID, err := n.restartClearedSession(work, site, owner, p)
	if err != nil {
		return result, err
	}
	return devicewire.SessionClearResult{OK: true, SessionID: wireids.SessionID(newID), PreviousSessionID: wireids.SessionID(id)}, nil
}

func (n Clear[E]) checkClearIdle(ctx context.Context, id string, site switchflow.Site, owner ClearOwner[E]) error {
	if err := n.screen.RefreshHost(ctx, site.Host()); err != nil {
		return ClearUnsupported("could not verify the current terminal Agent")
	}

	current, live := n.screen.Agent(id)
	if !live || current.PaneID != site.Agent().PaneID || n.switches.EngineOf(current) != n.switches.EngineOf(site.Agent()) || len(n.owners.AlsoOpenIn(id)) != 0 {
		return ClearUnsupported("the Agent does not have a unique live terminal")
	}
	if n.switches.UnderWay(id) || n.clearSessionBusy(id, current, owner) {
		return sessionexec.Refusal(proto.CodeClearBusy, "the Agent must be idle before clearing its context", nil)
	}
	return nil
}

// clearSessionBusy holds the shared status/work-send conditions; the owner adds its own signs of a running turn.
func (n Clear[E]) clearSessionBusy(id string, current host.Agent, owner ClearOwner[E]) bool {
	if current.AgentStatus != proto.StatusIdle && current.AgentStatus != proto.StatusDone ||
		n.workSent.Recent(current.PaneID, time.Now()) {
		return true
	}
	return owner.ClearBusy(id, current)
}

// planClear resolves the launcher and the launch record common to every family, then lets the owner work out its
// own cwd, mode, effort and conversation identity and validate the launcher.
func (n Clear[E]) planClear(ctx context.Context, id string, site switchflow.Site, owner ClearOwner[E], title string) (*ClearPlan[E], error) {
	engine := n.switches.EngineOf(site.Agent())
	launcher, known := n.switches.Own(id)
	if !known || n.drivers.OffLauncher(id) {
		return nil, sessionexec.Refusal(proto.CodeSwitchLauncherMissing, "the Agent's current launcher could not be resolved", nil)
	}
	before, _ := n.state.Snapshot(id)
	prev := before.View()
	p := &ClearPlan[E]{id: id, launcher: launcher, engine: engine, previous: prev, before: before, settings: inputwire.ClearSettings{Title: cmp.Or(title, prev.InheritedTitle())}}
	p.execution = n.drivers.ClearExecution(id, prev)

	if err := owner.PrepareClear(ctx, site, p); err != nil {
		return nil, err
	}
	if info, statErr := os.Stat(p.settings.Cwd); !filepath.IsAbs(p.settings.Cwd) || statErr != nil || !info.IsDir() {
		return nil, ClearUnsupported("the Agent's working directory could not be located")
	}
	return p, nil
}

func (n Clear[E]) restartClearedSession(ctx context.Context, site switchflow.Site, owner ClearOwner[E], p *ClearPlan[E]) (string, error) {
	stillIdle := func() error {
		if current, ok := n.screen.Agent(p.id); ok && current.PaneID == site.Agent().PaneID && n.clearSessionBusy(p.id, current, owner) {
			return sessionexec.Refusal(proto.CodeClearBusy, "the Agent became busy before it could exit", nil)
		}
		return nil
	}
	if quit, err := n.stops.Quit(ctx, p.id, site.Agent().PaneID, site.Host(), stillIdle); err != nil || !quit {
		var coded *rpc.Error
		if errors.As(err, &coded) && coded.Code == proto.CodeClearBusy {
			return "", err
		}
		return "", sessionexec.Refusal(proto.CodeClearNotStopped, fmt.Sprintf("the Agent did not quit: %v", err), nil)
	}

	leg := p.id
	if p.settings.Conversation != "" {
		leg = "agy-" + p.settings.Conversation // its row goes by the pane, which names no agent now
	}
	terminal := n.switches.Terminal(p.id, leg, site, owner.StillOpen)
	if err := terminal.AwaitShell(ctx); err != nil {
		return "", sessionexec.Refusal(proto.CodeClearFailedStopped, err.Error(), nil)
	}
	// A pane can outlive its process's cached identity. Drop the binding only after confirming that the shell is back.
	mark := owner.ReleaseForClear(site, p)
	// The cleared conversation restarts with a fresh session id; drop the old session's in-memory fold "Always"
	// grants with it (fold_grants.go).
	n.folds.ClearSession(p.id)

	retryCtx := context.WithValue(ctx, retryStartKey{}, p.before.Retry())
	freshCtx := context.WithValue(retryCtx, ClearKey{}, &Replacement{p.id, p.before, p.settings.Title})
	start, cancel := terminal.Starting(freshCtx, p.settings.Cwd)
	fresh, startErr := owner.OpenEmpty(start, site, p)
	cancel()
	if startErr == nil {
		startErr = sessionexec.FreshBindingError(fresh, site.Agent().PaneID, p.id, p.settings.SameID)
	}
	if startErr != nil {
		if sessionexec.MaybeDelivered(startErr) {
			// The command may have reached a CLI that is still starting: stop where it is, without a second start,
			// pane clear or rollback to the old conversation.
			return "", startErr
		}

		if p.settings.FreshID != "" {
			n.state.DetachPane(string(p.settings.FreshID))
		}
		err := terminal.Clear(ctx)
		if err == nil {
			err = owner.RestoreClear(retryCtx, terminal, site, p)
		}
		n.screen.Logf("session %s: clear start failed: %v; recovery: %v", p.id, startErr, err)
		if err != nil {
			owner.WithdrawExclusions(site, p)
			return "", sessionexec.Refusal(proto.CodeClearFailedStopped, fmt.Sprintf("the fresh start failed (%v), and the previous session could not resume (%v)", startErr, err), nil)
		}
		return "", sessionexec.Refusal(proto.CodeClearFailed, "the fresh start failed and the previous session resumed in its terminal", nil)
	}
	if fresh.SessionID != p.id {
		n.state.DetachPane(p.id)
		owner.ClearOldIdentity(site, p, fresh.SessionID)
		terminal.CarryTodo(ctx)
		if launch, ok := site.Host().(host.Launcher); ok && mark == p.id {
			n.tabs.MarkTab(ctx, launch, site.Ref(), fresh.SessionID)
		}
	} else {
		n.state.ClearContext(p.before)
		n.drivers.ForgetSettings(p.id)
		owner.FinishSameID(site, p)
	}
	n.book.DropUnrecorded(p.id)
	return fresh.SessionID, nil
}
