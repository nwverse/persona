package reclaim

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A finished Agent's terminal closes on its own after a grace period (#10111, docs/integrations/engines.md "Agents run
// in a terminal"). Since #4754 the pane an Agent leaves keeps its shell so its last output can be read and Resume can
// run in it; nothing closed it, and the shells piled up by the dozen. The node now closes such a pane once it has sat
// unchanged for the configured grace period, checking everything again under the session's recovery lock right before:
//
//   - Persona opened it for an Agent: herdr's persona_tab mark, Orca's live mark or the original Orca terminal
//     identity saved with the session (marks.go);
//   - no Agent is in it: the engine lists none there, no session the node tracks is bound to it, no failed start keeps
//     it for a retry, and no Codex is starting or waits for its thread there;
//   - only a shell is in front (herdr: pane.process_info), or, on Orca, Orca proves the shell at rest with nothing
//     else in the terminal (terminal.inspectProcess, restingShell); an engine that cannot say has nothing closed;
//   - no client has its terminal open;
//   - its screen has not changed for the whole grace period; any change starts the clock again.
//
// A pane the user opened has no mark and is never touched; neither is one the user picked for "Run Agent Here"
// (adoptedPane: newTab marks nothing there). Close closes the pane, its tab when it was the tab's only pane, and the
// engine drops a workspace only with its last tab: a workspace goes only when everything in it was such a terminal.
//
// Failure keeps a terminal rather than guessing: an engine that did not answer this round has nothing closed, a close
// that fails is tried again on a later round after the checks, and the clocks live in memory, so a node restart closes
// a terminal later, never sooner. Resume needs nothing new: within the grace period it runs in the kept shell
// (inKeptTerminal, under the same recovery lock), after it in a new tab, as after the user closed the terminal.

// finishedPane is a terminal that may be a finished Agent's: the pane as the last snapshot showed it.
type finishedPane struct {
	p  host.Agent
	h  host.Host
	id string // the session the mark names; "" or "agent" when the start did not know it yet
}

// restingShell is a host that can say a pane holds its shell at rest and nothing else: the shell in front, no job
// behind it or stopped, no output since it looked (Orca: terminal.inspectProcess's idleShellProven). The grace-period
// close asks it instead of the programs in front, which say nothing of the jobs behind the shell (#17039).
type restingShell interface {
	PaneShellAtRest(ctx context.Context, pane host.PaneRef) (bool, error)
}

// Run closes finished Agents' terminals after the grace period until ctx ends.
func (a Automatic) Run(ctx context.Context) {
	n := a.flow
	grace := a.grace
	if grace <= 0 {
		return
	}
	t := time.NewTicker(finishedCloseTick(grace))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if closed := a.Round(ctx, time.Now()); len(closed) > 0 {
				_ = n.inventory.RefreshHostInventory(ctx, false)
				n.announce.NotifySessions()
			}
		}
	}
}

// finishedRestState distinguishes a pane affirmatively at rest from one affirmatively busy and from a transient read
// or engine error (which never closes the pane and never wipes an already running grace clock).
type finishedRestState struct{ name string }

var (
	restBusy    = finishedRestState{"busy"}
	restUnknown = finishedRestState{"unknown"}
	restAtRest  = finishedRestState{"at rest"}
)

// Round is one look: a fresh snapshot of every host, the clocks of the terminals at rest moved on, and
// the ones whose grace period is over closed. It returns the panes it closed.
func (a Automatic) Round(ctx context.Context, now time.Time) []string {
	n := a.flow
	grace := a.grace
	if grace <= 0 {
		return nil
	}
	start := time.Now()
	if err := n.inventory.RefreshHostInventory(ctx, false); err != nil {
		return nil // no engine answered: nothing is closed this round
	}
	herdrMarks := n.reconcileHerdrTabMarks(ctx)
	herdrWorktreeMarks := n.reconcileHerdrWorktreeMarks(ctx)
	var closed []string
	seen := map[string]bool{}
	for _, c := range n.finishedPanes(start, "", herdrMarks, herdrWorktreeMarks) {
		seen[c.p.PaneID] = true
		screen, state := n.finishedAtRest(ctx, c)
		n.mu.Lock()
		if n.book.finishedSince == nil {
			n.book.finishedSince = map[string]finishedClock{}
		}
		clock, had := n.book.finishedSince[c.p.PaneID]
		switch state {
		case restBusy:
			delete(n.book.finishedSince, c.p.PaneID)
		case restUnknown:
			// Transient error: keep any existing clock intact; never close without a clean read.
		case restAtRest:
			if !had || clock.screen != screen {
				n.book.finishedSince[c.p.PaneID] = finishedClock{since: now, screen: screen}
			}
		}
		n.mu.Unlock()
		idle := now.Sub(clock.since)
		minimum := grace
		if c.h.Kind() == host.Herdr && n.peer != nil && !a.override {
			minimum = time.Minute
		}
		if state != restAtRest || !had || clock.screen != screen || idle < minimum {
			continue
		}
		if a.closeFinishedPane(ctx, c, screen, herdrMarks, herdrWorktreeMarks, idle) {
			closed = append(closed, c.p.PaneID)
		}
	}
	n.mu.Lock()
	v := n.panes.View()
	for pane := range n.book.finishedSince {
		if !seen[pane] && hostAnsweredSince(v, pane, start) {
			delete(n.book.finishedSince, pane)
		}
	}
	// Closed, or its engine restarted: a record never outlives its terminal.
	for pane := range n.book.agentTerms {
		if !inFreshLayout(v, pane, start) {
			delete(n.book.agentTerms, pane)
		}
	}
	for pane := range n.book.agentRoots {
		if !inFreshLayout(v, pane, start) {
			delete(n.book.agentRoots, pane)
		}
	}
	for pane := range n.book.herdrTabMarks {
		if !inFreshLayout(v, pane, start) {
			delete(n.book.herdrTabMarks, pane)
		}
	}
	for pane := range n.book.herdrWorktreeMarks {
		if !inFreshLayout(v, pane, start) {
			delete(n.book.herdrWorktreeMarks, pane)
		}
	}
	n.mu.Unlock()
	return closed
}

func (n Flow) finishedOrcaScreen(ctx context.Context, h orcaTerminal, id, pane string, st record.View) ([32]byte, bool) {
	t, _, err := n.orcaStoppedTarget(ctx, h, id, pane, st)
	if err != nil || t.Handle == "" {
		return [32]byte{}, false
	}
	screen, err := h.CloseRuntime().ReadOriginal(ctx, t)
	if err != nil {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(t.IncarnationID + "\x00" + screen)), true
}

// hostAnsweredSince reports whether pane's host produced a fresh snapshot at or after since.
func hostAnsweredSince(v panes.View, pane string, since time.Time) bool {
	kind := host.ParsePane(pane).Kind
	l, ok := v.LayoutOf(kind)
	return ok && !l.At().Before(since)
}

// inFreshLayout: pane is in the snapshot its host gave at or after since; true when that host has not answered since
// (nothing is known about it then).
func inFreshLayout(v panes.View, pane string, since time.Time) bool {
	kind := host.ParsePane(pane).Kind
	l, ok := v.LayoutOf(kind)
	if !ok || l.At().Before(since) {
		return true
	}
	for p := range l.Panes() {
		if p.PaneID == pane {
			return true
		}
	}
	return false
}

// finishedPanes are the terminals that may be finished Agents' in the snapshots taken at or after since (only pane,
// when given): owned by Persona, no Agent in them or bound to them, not kept for a retry, not being watched. The first
// shell of a worktree the assistant made for an Agent (WorktreeToken, #10624) is one too, once every other
// pane of its workspace is such a terminal (or another such shell): never while an Agent, or anything the user
// opened, is still in that workspace.
func (n Flow) finishedPanes(since time.Time, only string, herdrMarks map[string]string, herdrWorktreeMarks map[string]bool) []finishedPane {
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	inUse := map[string]bool{}
	for _, a := range v.Agents() {
		inUse[a.PaneID] = true
	}
	var out []finishedPane
	for _, h := range n.hosts.All() {
		switch h.Kind() {
		case host.Herdr, host.Orca:
		default:
			continue // other engines keep their terminals as before
		}
		l, ok := v.LayoutOf(h.Kind())
		if !ok || l.At().Before(since) {
			continue // this host did not answer this round
		}
		_, marks := h.(host.MetadataReporter)
		agentDone := map[string]finishedPane{} // pane -> a finished Agent terminal
		var roots []host.Agent
		for p := range l.Panes() {
			if p.PaneID == "" {
				continue
			}
			if c, ok := n.finishedAgentPaneLocked(v, h, p, inUse, herdrMarks); ok {
				agentDone[p.PaneID] = c
			} else if n.worktreeShellLocked(v, p, marks, inUse, herdrWorktreeMarks) {
				roots = append(roots, p)
			}
		}
		for p := range l.Panes() {
			if c, ok := agentDone[p.PaneID]; ok && (only == "" || p.PaneID == only) {
				out = append(out, c)
			}
		}
		for _, r := range roots {
			if only != "" && r.PaneID != only {
				continue
			}
			alone := true
			for p := range l.Panes() {
				if p.PaneID == "" || p.PaneID == r.PaneID || p.WorkspaceID != r.WorkspaceID {
					continue
				}
				if _, done := agentDone[p.PaneID]; !done && !slices.ContainsFunc(roots, func(q host.Agent) bool { return q.PaneID == p.PaneID }) {
					alone = false // an Agent, a start, a viewer or the user's own pane is still here
					break
				}
			}
			if alone && r.WorkspaceID != "" {
				out = append(out, finishedPane{p: r, h: h})
			}
		}
	}
	return out
}

// finishedAgentPaneLocked: p is a terminal Persona opened for an Agent that has finished (finishedPanes). n.mu held.
func (n Flow) finishedAgentPaneLocked(v panes.View, h host.Host, p host.Agent, inUse map[string]bool, herdrMarks map[string]string) (finishedPane, bool) {
	if p.Agent != "" || inUse[p.PaneID] {
		return finishedPane{}, false
	}
	id := n.book.Owner(n.state, v, p)
	if id == "" && h.Kind() == host.Herdr {
		id = herdrMarks[p.PaneID]
	}
	if id == "" {
		return finishedPane{}, false // not one Persona opened for an Agent
	}
	if bound := v.Session(p.PaneID); bound != "" {
		if a, running := v.AgentOK(bound); running && (a.PaneID == "" || a.PaneID == p.PaneID) {
			return finishedPane{}, false
		}
		if id == "" || id == "agent" {
			id = bound
		} else if h.Kind() == host.Herdr && id != bound {
			return finishedPane{}, false
		}
	}
	otherLive := false
	if nodeclient.ValidSessionID(id) {
		if a, running := v.AgentOK(id); running && a.PaneID != "" && a.PaneID != p.PaneID {
			otherLive = true // the session moved to another pane; watching or starting it there does not hold this old shell
		}
	}
	if n.kept.Kept(p.PaneID) || v.Wait(p.PaneID) != nil || v.Starting(p.PaneID) {
		return finishedPane{}, false
	}
	if n.terms.Of(n.prefix+p.PaneID) != nil || (!otherLive && nodeclient.ValidSessionID(id) && n.terms.Of(id) != nil) {
		return finishedPane{}, false // someone has it open
	}
	if !otherLive && nodeclient.ValidSessionID(id) {
		if n.starts.Starting(id) {
			return finishedPane{}, false
		}
	}
	return finishedPane{p: p, h: h, id: id}, true
}

// worktreeShellLocked: p is the first shell of an Agent's worktree (markWorktreeShell), with no Agent in it, not
// bound to a session and nobody watching it. n.mu held.
func (n Flow) worktreeShellLocked(v panes.View, p host.Agent, marks bool, inUse map[string]bool, herdrWorktreeMarks map[string]bool) bool {
	if p.Agent != "" || inUse[p.PaneID] || v.Session(p.PaneID) != "" || n.terms.Of(n.prefix+p.PaneID) != nil {
		return false
	}
	if n.kept.Kept(p.PaneID) || v.Wait(p.PaneID) != nil || v.Starting(p.PaneID) {
		return false
	}
	if marks {
		return (p.Tokens[WorktreeToken] != "" || herdrWorktreeMarks[p.PaneID]) && p.Tokens[TabToken] == ""
	}
	return n.book.agentRoots[p.PaneID]
}

// finishedAtRest says whether c's pane holds only its shell, and hashes its screen; restBusy when a non-shell program
// or background job runs (restarts the clock), restUnknown on a transient read or RPC error (never closes, keeps an
// existing clock intact). An engine that can prove its shell at rest (restingShell: herdr, Orca) is asked that; else
// the programs in front must all be shells. "No agent process carries the pane" is not asked: a dev server, an editor
// or a CLI Persona does not know is none either (#17039).
func (n Flow) finishedAtRest(ctx context.Context, c finishedPane) (screen [32]byte, state finishedRestState) {
	if h, ok := c.h.(orcaTerminal); ok && nodeclient.ValidSessionID(c.id) {
		if st, _ := n.state.Get(c.id); st.OrcaTerminal() != nil {
			if hash, ok := n.finishedOrcaScreen(ctx, h, c.id, c.p.PaneID, st); ok {
				return hash, restAtRest
			}
			return screen, restBusy
		}
	}
	ref := n.hosts.Ref(c.p.PaneID)
	switch h := c.h.(type) {
	case restingShell:
		rest, err := h.PaneShellAtRest(ctx, ref)
		if err != nil {
			if errors.Is(err, host.ErrTerminalFinished) || herdr.IsPaneNotFound(err) {
				return screen, restBusy
			}
			return screen, restUnknown
		}
		if !rest {
			return screen, restBusy
		}
	case host.ForegroundNamer:
		names, err := h.PaneForeground(ctx, ref)
		if err != nil {
			if errors.Is(err, host.ErrTerminalFinished) || herdr.IsPaneNotFound(err) {
				return screen, restBusy
			}
			return screen, restUnknown
		}
		if len(names) == 0 || !AllShells(names) {
			return screen, restBusy
		}
	default:
		return screen, restBusy
	}
	hash, ok := readFinishedScreen(ctx, c.h, ref, herdr.ErrTruncated)
	if !ok {
		return screen, restUnknown
	}
	return hash, restAtRest
}

// closeFinishedPane closes c's pane when, under its session's recovery lock (a Resume holds it while it picks the kept
// shell) and on a fresh snapshot of its host, it is still a finished Agent's terminal showing screen. A lock held now
// or a failed close leaves it for a later round.
func (a Automatic) closeFinishedPane(ctx context.Context, c finishedPane, screen [32]byte, herdrMarks map[string]string, herdrWorktreeMarks map[string]bool, idle time.Duration) bool {
	n := a.flow
	if nodeclient.ValidSessionID(c.id) {
		release, ok := n.directory.Recovery().TryTake(c.id)
		if !ok {
			return false
		}
		defer release()
	}
	st, _ := n.state.Get(c.id)
	if h, ok := c.h.(orcaTerminal); ok && nodeclient.ValidSessionID(c.id) && st.OrcaTerminal() != nil {
		unlock, ok := n.directory.Writes().TryTake(c.id)
		if !ok {
			return false
		}
		defer unlock()
		closed, err := n.closeStoppedOrca(ctx, h, c.id, c.p.PaneID, st, func() error {
			if current, ok := n.finishedOrcaScreen(ctx, h, c.id, c.p.PaneID, st); !ok || current != screen || len(n.finishedPanes(time.Time{}, c.p.PaneID, nil, nil)) != 1 {
				return orca.TerminalChangedRefusal()
			}
			return nil
		})
		if err != nil {
			log.Printf("finished terminal %s (session %s): close failed, trying again later: %v", c.p.PaneID, c.id, err)
		}
		return closed
	}
	org, ok := c.h.(host.Organizer)
	if !ok {
		return false
	}
	// Sample before the reclaim query: it can wait on the manager for seconds, during which a retried start cache can
	// update RanAt. The post-close identity check then keeps the binding instead of reclaiming the new run.
	run, canReclaim := n.state.FinishedRun(c.id)
	if c.h.Kind() == host.Herdr && !a.queryTerminalReclaim(ctx, c.id, idle) {
		return false
	}
	start := time.Now()
	if err := n.inventory.RefreshHostInventory(ctx, false, c.h); err != nil {
		return false
	}
	again := n.finishedPanes(start, c.p.PaneID, herdrMarks, herdrWorktreeMarks)
	if len(again) != 1 {
		return false // an Agent, a viewer or a start came in the meantime, or the pane is gone
	}
	now, state := n.finishedAtRest(ctx, again[0])
	if state != restAtRest || now != screen {
		return false
	}
	p := again[0].p
	if c.h.Kind() == host.Herdr {
		if again[0].id != c.id {
			return false
		}
		if err := SaveTerminalTail(ctx, c.h, n.hosts.Ref(p.PaneID), c.id, n.dir, localpath.WriteAtomic); err != nil {
			log.Printf("finished terminal %s: could not save terminal tail: %v", p.PaneID, err)
			return false
		}
		start = time.Now()
		if err := n.inventory.RefreshHostInventory(ctx, false, c.h); err != nil {
			return false
		}
		again = n.finishedPanes(start, p.PaneID, herdrMarks, herdrWorktreeMarks)
		if len(again) != 1 || again[0].id != c.id || again[0].p.TabID != p.TabID ||
			again[0].p.WorkspaceID != p.WorkspaceID {
			return false
		}
		now, state = n.finishedAtRest(ctx, again[0])
		if state != restAtRest || now != screen {
			return false
		}
	}
	if err := org.Close(ctx, n.hosts.Ref(p.PaneID), p.WorkspaceID, p.TabID); err != nil {
		if herdr.IsPaneNotFound(err) || errors.Is(err, host.ErrTerminalFinished) {
			n.mu.Lock()
			delete(n.book.finishedSince, p.PaneID)
			delete(n.book.herdrTabMarks, p.PaneID)
			delete(n.book.herdrWorktreeMarks, p.PaneID)
			n.mu.Unlock()
			return false
		}
		log.Printf("finished terminal %s (session %s): close failed, trying again later: %v", p.PaneID, c.id, err)
		return false
	}
	// Detach a verified reclaimed pane from this run or across a personad hot restart on the same host epoch.
	if h, ok := c.h.(interface {
		ReclaimedPaneGone(context.Context, string) bool
	}); ok && nodeclient.ValidSessionID(c.id) && canReclaim &&
		run.Detachable(p.PaneID, n.boot, n.inventory.RestartBoundaryForPane(p.PaneID)) &&
		!n.inventory.StartingSession(c.id) && h.ReclaimedPaneGone(ctx, p.PaneID) &&
		n.ConfirmHerdrPaneGone(ctx, c.id, p.PaneID) == nil && !n.inventory.StartingSession(c.id) {
		n.state.ReclaimPane(ctx, c.id, run, func(commit func(current func() bool, book *panes.PaneBook, grants panes.GrantStore)) {
			n.mu.Lock()
			defer n.mu.Unlock()
			commit(func() bool { return host.SameHost(n.hosts.Get(c.h.Kind()), c.h) }, n.panes, n.grants)
		})
	}
	n.mu.Lock()
	if owner := n.panes.View().Session(p.PaneID); owner == "" || owner == c.id {
		delete(n.book.finishedSince, p.PaneID)
		delete(n.book.agentTerms, p.PaneID)
		delete(n.book.agentRoots, p.PaneID)
		delete(n.book.herdrTabMarks, p.PaneID)
		delete(n.book.herdrWorktreeMarks, p.PaneID)
	}
	n.mu.Unlock()
	log.Printf("finished terminal %s (session %s): closed after its grace period", p.PaneID, c.id)
	return true
}

// Allowed asks the manager before a task or automatic session close.
func (a Automatic) Allowed(ctx context.Context, id string) bool {
	return a.queryTerminalReclaim(ctx, id, -1)
}

func (a Automatic) queryTerminalReclaim(ctx context.Context, id string, idle time.Duration) bool {
	n := a.flow
	grace := a.grace
	if grace <= 0 {
		return false
	}
	if n.peer == nil {
		return true
	}
	if !nodeclient.ValidSessionID(id) {
		id = ""
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var reply assistantwire.TerminalReclaimReply
	q := assistantwire.TerminalReclaimQuery{
		SessionID: wireids.SessionID(id), GraceSeconds: int64((grace-1)/time.Second) + 1,
		GraceOverride: a.override,
	}
	if idle >= 0 {
		seconds := int64(idle / time.Second)
		q.IdleSeconds = &seconds
	}
	err := n.peer.Call(check, assistantwire.NodeTerminalReclaim, q, &reply)
	return err == nil && reply.Allowed && (idle < 0 || idle >= grace || reply.IdleChecked)
}
