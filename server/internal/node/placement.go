package node

import (
	"context"
	"errors"
	"iter"
	"log"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// refreshHosts takes one snapshot of every host, or of only the hosts given: agents plus the space / slot names shown
// as space / slot. The hosts are asked concurrently, each bounded by its own client's timeouts, so a slow host never
// holds up the other host of a combined engine. It fails only when no host answered; a host that did not answer keeps
// the agents it gave last. A host that is not running (host.ErrNotRunning: herdr-core without its socket) answered.
// It has no agents, except a claude pane a live process still names (drivenAgentsWhileDown): the socket can vanish
// while that process and its terminal keep running, and clearing the row made a send resume the session.
func (n *Node) refreshHosts(ctx context.Context, only ...host.Host) error {
	return n.refreshHostInventoryWithFailures(ctx, false, nil, nil, only...)
}

// refreshHostsWithFailures refreshes only (or every host when empty) and reports which host kinds failed to answer.
// host.ErrNotRunning counts as an answer (not a failure).
func (n *Node) refreshHostsWithFailures(ctx context.Context, only ...host.Host) (map[string]bool, error) {
	failed := map[string]bool{}
	err := n.refreshHostInventoryWithFailures(ctx, false, failed, nil, only...)
	return failed, err
}

// RefreshHostInventory retains the display's tolerant refresh by default. An
// update evidence producer must request every host and reject cached fallbacks.
func (n *Node) RefreshHostInventory(ctx context.Context, strict bool, only ...host.Host) error {
	return n.refreshHostInventoryWithFailures(ctx, strict, nil, nil, only...)
}

// drivenPaneRefs projects the pane variables of running Claude processes.
// The scan consumes this evidence only for a host that reported it was down.
func (n *Node) drivenPaneRefs() iter.Seq[string] {
	if paneEnvOfPID == nil {
		return nil
	}
	return func(yield func(string) bool) {
		for _, c := range n.liveClaudes() {
			for _, ref := range scan.DrivenPanes(c.pid, c.Kind, c.Spare, n.panesOfPID) {
				if !yield(ref) {
					return
				}
			}
		}
	}
}

func (n *Node) refreshHostInventoryWithFailures(ctx context.Context, strict bool, failed map[string]bool, proof *func() bool, only ...host.Host) error {
	return n.panes.RefreshGate().RunRefresh(ctx, strict, proof != nil, func() error {
		if n.sessionScope != nil {
			if strict {
				return errors.New("scoped node cannot attest complete host inventory")
			}
			return nil
		}

		merge, err := scan.New(n.hosts, &n.panes).Survey(ctx, strict, proof != nil, only, n.lookAtSnapshotWithRaw, n.drivenPaneRefs(), failed)
		if err != nil || merge == nil {
			return err
		}
		return n.commitHostScan(merge, proof)
	})
}

func (n *Node) refreshHostForPaneStrict(ctx context.Context, h host.Host, paneID string) error {
	if n.sessionScope != nil {
		return errors.New("scoped node cannot verify live host state")
	}
	merge, err := scan.New(n.hosts, &n.panes).StrictPane(ctx, h, paneID, n.lookAtSnapshotWithRaw)
	if err != nil {
		return err
	}
	return n.commitHostScan(merge, nil)
}

func (n *Node) commitHostScan(merge *scan.Merge, proof *func() bool) error {
	committed, err := merge.Commit(n.setAgentsAtGen, proof)
	if err != nil || !committed {
		return err
	}
	n.backfillResume(merge.Rows())
	if merge.HasLayout() {
		n.events.PanesChanged(&n.panes)
	}
	return nil
}

// lookAtSnapshotWithRaw joins compatible CLI and Antigravity evidence to the
// host's answer before placement. A fallback list has no panes to enrich.
func (n *Node) lookAtSnapshotWithRaw(ctx context.Context, h host.Host, epoch, seq uint64, strict bool, targetPane string) ([]host.Agent, map[string]string, bool, error) {
	inventory := scan.New(n.hosts, &n.panes)
	agents, observed, full, err := inventory.Read(ctx, h, epoch, seq, strict, targetPane)
	if err != nil {
		return nil, nil, false, err
	}
	if !full {
		return agents, n.enrichAgyPresence(ctx, h, agents), false, nil
	}
	agents = append(agents, n.traexSnapshotAgents(ctx, observed, agents)...)
	raw := n.enrichAgyPresence(ctx, h, agents)
	live := func(yield func(string, string) bool) {
		for _, c := range n.liveClaudes() {
			if !yield(c.SessionID, c.Kind) {
				return
			}
		}
	}
	return append(agents, inventory.ClaudeGraceAgents(observed, agents, live)...), raw, true, nil
}

// placeIn fills the space / slot fields of a live session; its space role is the home space's as panes.list marks it
// (panes_home.go), so clients never match a label.
func (n *Node) placeIn(s *proto.Session, a host.Agent) {
	kind := n.hosts.Ref(a.PaneID).Kind
	h := n.hosts.Get(kind)
	l, _ := n.panes.View().LayoutOf(kind)
	w, wok := l.Space(a.WorkspaceID)
	home := wok && scan.HomeSpaceCandidate(h, w) && scan.HomeSpaceIn(h, l) == w.ID
	t, tok := l.Slot(a.TabID)
	pi, piok := l.PaneIndex(a.PaneID)
	s.SpaceKind, s.SpaceID, s.SlotID = kind, a.WorkspaceID, a.TabID
	s.SpaceRole = proto.SessionSpaceOrdinary
	if wok {
		s.SpaceName, s.SpaceIndex, s.ParentSpaceID = w.Label, int32(w.Number), w.ParentID
	}
	if home {
		s.SpaceRole = proto.SessionSpaceHome
	}
	if tok {
		s.SlotName, s.SlotIndex = t.Label, int32(t.Number)
	}
	s.PaneIndex = nil
	if piok {
		s.PaneIndex = &pi
	}
	if a.Tokens != nil && a.Tokens["persona_from"] != "" {
		s.SpawnFrom = a.Tokens["persona_from"]
		if s.SpawnFrom != "" {
			s.SetAgentIntroduced(true)
		}
	}
}

// setAgents maps live claude agents to session ids: the host's own report when it knows (herdr's claude integration),
// else what our hooks told us about the pane, else the newest transcript in the agent's project directory.
func (n *Node) setAgents(agents []host.Agent) {
	n.setAgentsAt(agents, n.panes.View().Epoch(), nil)
}

// setAgentsAt is setAgents for a refresh of engine epoch: false (nothing set) when the engine changed since. heard is
// the hosts that answered the refresh (nil: every host): only their panes' processes are asked for. The merge covers
// every host's agents, and asking all of them tied each host's refresh to the others' I/O (#5816): Orca's poll every
// second asked herdr, and herdr's refresh ran Orca's process scan (three ps runs, about 0.2 s on a Mac). A pane of
// another host keeps the pid its own refresh found (sessionFromKnownProcess), and is looked at again only by that
// host's refresh. Ownership's rule 1 still asks every candidate's host (resolve).
func (n *Node) setAgentsAt(agents []host.Agent, epoch uint64, heard map[string]bool) bool {
	committed, _ := n.setAgentsAtGen(agents, epoch, 0, heard)
	return committed
}

// setAgentsAtGen is setAgentsAt for merge gen of the hosts' rows (0: none). It sets nothing (committed false) when a newer
// merge was written already, and says when the engine changed since (epochChanged).
func (n *Node) setAgentsAtGen(agents []host.Agent, epoch, gen uint64, heard map[string]bool) (committed, epochChanged bool) {
	procs := n.liveClaudes()
	liveByPID := make(map[int]string, len(procs))
	var interactive []string
	for _, p := range procs {
		if p.pid > 0 && p.SessionID != "" {
			liveByPID[p.pid] = p.SessionID
		}
		if p.Kind == "interactive" && p.ParkedJobID == "" {
			interactive = append(interactive, p.SessionID)
		}
	}
	claims := n.listPolicy.Claim(&n.mu, &n.panes, &n.observations, &n.owners, n.logger, agents, heard, interactive, liveByPID,
		parkedClaudeSessions(procs), n.botmux().Threads(agents, traexAgent, n.botmuxRollouts), claudeCLI{plainCLI{n}}, n, &n.cursor, n.home, n.cursorRecord)
	codex := claims.CodexPanes()
	if n.codexPool != nil {
		n.codexPaneReads.Retain(codex)
	}
	paneDeadline := time.Now().Add(n.CodexHomeListBudget())
	pidOf := func(a host.Agent) (int, string, time.Time) {
		return codexhome.ResolvePanePID(a, procStartMarkOf, func(pane string) (int, string) {
			if n.codexPool == nil {
				return 0, ""
			}
			return n.codexPool.PaneProcess(pane)
		})
	}
	var (
		after            []func()
		releasedBindings [][2]string
		committedView    panes.View
		guessedCodex     map[string]string
		unknownCodex     map[string]string
		outcome          = panes.ScanStale
	)
	for outcome == panes.ScanStale {
		view := n.panes.View()
		n.mu.Lock()
		hookBefore := n.hookBook.Bindings()
		n.mu.Unlock()
		paneUpdate, restartedCodex, leftCodex := n.codexPanes.PlanObserve(codex, maps.Collect(view.All()), view.Starting, pidOf, heard, time.Now(), view.IdlePaneAllowed)
		decision := claims.Resolve(view, &n.codexPanes, paneUpdate, restartedCodex, hookBefore, paneDeadline, n.waitDriver(), n.identityReader())
		curM := decision.Rows()
		guessedCodex, unknownCodex = decision.Provenance()
		grants := n.reports().SweepingGrants(n.reports().ResolveCodexRows(curM))
		releasedBindings = releasedBindings[:0]
		n.mu.Lock()
		plan, moves, then := n.judgeScanWithRestartedLocked(view, epoch, gen, curM, claims.Parked(), decision.Manual(), heard, restartedCodex)
		plan = decision.Apply(view, plan)
		plan = plan.WithOnRelease(func(pane, session string) {
			releasedBindings = append(releasedBindings, [2]string{pane, session})
		}).WithOnCommit(func(cv panes.View) {
			committedView = cv
			n.codexPanes.Commit(paneUpdate, guessedCodex, unknownCodex)
		})
		plan = decision.WithHeard(plan)
		if outcome = n.panes.CommitScan(grants, plan); outcome == panes.ScanCommitted {
			n.hookBook.Prune(hookBefore, leftCodex, restartedCodex)
			if decision.RestoresWaits() {
				n.waitDriver().Start()
			}
			after = then
			n.followScanLocked(agents, moves)
		}
		n.mu.Unlock()
	}
	if outcome == panes.ScanCommitted {
		for _, r := range releasedBindings {
			n.state.LeaveSwitchPane(r[1], r[0])
		}
		n.codexPool.ObserveExitsWith(committedView, guessedCodex, unknownCodex)
	}
	// Session state moved to a pane's real id is written once mu is released: a write tells the hub (record.Store.Connect).
	for _, do := range after {
		do()
	}
	return outcome == panes.ScanCommitted, outcome == panes.ScanEngineChanged
}

// judgeScanLocked holds what a scan found against v, who runs where: found has a row for each session, onList marks the
// parked ones on Claude's agents list, manual are the Codex of the user's that no session is known for, and heard is as
// setAgentsAt has it. It returns the plan to commit and, for once it is, whose launch records move and what to do
// after n.mu is released.
func (n *Node) judgeScanLocked(v panes.View, epoch, gen uint64, found map[string]host.Agent, onList map[string]bool, manual []host.Agent, heard map[string]bool) (plan panes.ScanPlan, moves []launchMove, after []func()) {
	return n.judgeScanWithRestartedLocked(v, epoch, gen, found, onList, manual, heard, nil)
}

func (n *Node) judgeScanWithRestartedLocked(v panes.View, epoch, gen uint64, found map[string]host.Agent, onList map[string]bool, manual []host.Agent, heard map[string]bool, restartedCodex map[string]string) (plan panes.ScanPlan, moves []launchMove, after []func()) {
	m := maps.Clone(found)
	for id, a := range found {
		if codexask.IsWaitID(id) && v.Session(a.PaneID) != id {
			// The look for threads won a concurrent refresh. Follow the current binding, including a pane that left.
			delete(m, id)
			_, isRestarted := restartedCodex[a.PaneID]
			if bound := v.Session(a.PaneID); bound != "" && !isRestarted && !codexask.IsWaitID(bound) && !sessionlist.LiveTaken(m, bound) {
				m[bound] = a
			}
		}
	}
	waits := map[string]*panes.Wait{}
	for _, a := range manual {
		if waits[a.PaneID] != nil {
			continue // its host listed the pane twice
		}
		if v.Starting(a.PaneID) || n.state.IsLoading() {
			continue // the app's start, or the manager's stored binding, has the identity for this pane
		}
		_, isRestarted := restartedCodex[a.PaneID]
		if bound := v.Session(a.PaneID); bound != "" && !isRestarted {
			if !sessionlist.LiveTaken(m, bound) {
				m[bound] = a // another refresh already created its row or attached its thread
			}
			continue
		}
		// Its own row until its thread is known. Only Persona starts have a recorded launcher.
		w := panes.NewWait(codexask.WaitID(), a.PaneID, firstNonEmpty(a.ForegroundCwd, a.Cwd), time.Now().UTC(), true, restartedCodex[a.PaneID])
		m[w.ID()] = a
		waits[w.Pane()] = w
		after = append(after, func() { // for a restart, unless its thread was identified or its pane went by now
			n.mu.Lock()
			n.waitDriver().Start()
			n.mu.Unlock()
			n.state.RecordManualWait(w, time.Now, n.bindings().Observe)
		})
	}
	// A pane that now runs another session than it did: rare, and the first thing to look at when a session drops off
	// the live list while its agent runs (#5463: a tmux worker took its manager's pane).
	was := map[string]string{}
	for id, a := range v.Agents() {
		if a.PaneID != "" {
			was[a.PaneID] = id
		}
	}
	for id, a := range m {
		if old := was[a.PaneID]; a.PaneID != "" && old != "" && old != id {
			after = append(after, func() { log.Printf("agents: pane %s runs session %s now, not %s", a.PaneID, id, old) })
		}
	}
	// A pane first listed by its fallback id (omp-w1-p2), then by its session: a client holding the fallback row keeps
	// working (pifamily.go).
	plan = panes.NewScanPlan(v, epoch, gen, m, onList, n.agyScan(v, m, heard))
	for _, w := range waits {
		plan = plan.WithManualWait(w)
	}
	for id, a := range m {
		if a.PaneID == "" {
			continue
		}
		cursorUpgrade, cursorRebind := false, false
		if a.Agent == cursorAgent && !cursor.IsBotmux(a) { // botmux names its own at each look: no binding to keep
			cursorUpgrade, cursorRebind = cursor.ClassifyPaneTransition(was[a.PaneID], v.Session(a.PaneID), id)
		}
		if old := was[a.PaneID]; old != "" && old != id &&
			(!validID(old) && light.IsPiFamily(a.Agent) || cursorUpgrade) {
			plan = plan.WithAlias(old, panes.NewAlias(id, a.PaneID))
			// The pane is the session's now: herdr's restore and a later send find the real id (herdrresume.go stays
			// out of a fallback id it cannot resume).
			prevBound := v.Session(a.PaneID)
			source, sourceExists := n.state.Get(old)
			matchedAtScan := sourceExists && source.Pane() == a.PaneID
			// The placeholder may already have been claimed by the session an earlier committed scan found, whose
			// deferred write has not run yet. A second session on the same pane must not take that start record.
			claimed, claimedByOther := v.Alias(old)
			plan = plan.WithRelabel(a.PaneID, id)
			// A manual Cursor pane has no start record: only the pane binding is kept, so a node restart restores
			// cursor-cli-<uuid> without marking the session as StartedByPersona. A start record that is not id's to take
			// still leaves id the pane, and the session bound there before without it.
			after = append(after, func() {
				if (!claimedByOther || claimed == id) &&
					n.state.TransferPaneStart(id, a.PaneID, old, matchedAtScan, time.Now, n.bindings().Observe, prevBound) {
					return
				}
				if _, started := n.state.Get(old); started || cursorUpgrade {
					n.state.RecordPaneMove(id, a.PaneID, time.Now, n.bindings().Observe, prevBound)
				}
			})
			if l, ok := n.launches.Of(a.PaneID); ok && l.ID == old {
				move := launchMove{a.PaneID, old, id, a.Agent == cursorAgent}
				moves = append(moves, move)
				if move.again {
					after = append(after, func() { n.reportCursorResumeMove(move, l) })
				}
			}
		} else if cursorRebind {
			// Keep n.panes and persisted pane binding pointing at the pane's current Cursor conversation (first link
			// or /new / /resume). Never carry over task/model/history metadata from a different prior conversation.
			prevBound := v.Session(a.PaneID)
			plan = plan.WithRelabel(a.PaneID, id)
			if l, ok := n.launches.Of(a.PaneID); ok && l.Agent == cursorAgent && l.ID != id {
				move := launchMove{a.PaneID, l.ID, id, true}
				moves = append(moves, move)
				after = append(after, func() { n.reportCursorResumeMove(move, l) })
			}
			// After a node restart the pane may be linked on its first listing, so it never passes through the
			// placeholder branch above: a start record still under the pane's own placeholder (cursor-<pane>) is the
			// same pane's, and moves to the conversation so a Persona start stays Persona's.
			if prevBound != "" && prevBound == otherSession(a) {
				_, linked := n.state.Get(id)
				if st, ok := n.state.Get(prevBound); ok && !linked && st.Pane() == a.PaneID {
					plan = plan.WithAlias(prevBound, panes.NewAlias(id, a.PaneID))
					after = append(after, func() { n.state.TransferPaneStart(id, a.PaneID, prevBound, true, time.Now, n.bindings().Observe) })
					continue
				}
			}
			after = append(after, func() { n.state.RecordPaneMove(id, a.PaneID, time.Now, n.bindings().Observe, was[a.PaneID], prevBound) })
		}
	}
	return plan, moves, after
}

// followScanLocked is what goes with a committed scan of agents: the launch records move with their panes' sessions.
func (n *Node) followScanLocked(agents []host.Agent, moves []launchMove) {
	for _, m := range moves {
		n.launches.Move(m.pane, m.from, m.to, m.again)
	}
	// herdr's omp integration reports the session file: what resuming a stopped one needs (ompresume.go); the light
	// owner keeps the id -> file map privately.
	for _, a := range agents {
		if a.Agent == ompAgent {
			if p := a.SessionPath(); p != "" {
				if id := a.SessionID(); id != "" {
					n.ompLocal.RecordFile(id, p)
				}
			}
		}
	}
	n.observations.Prune(n.panes.View())
}

// agyScan is what the scan that found m, judged by v, knows of its Antigravity panes besides the rows. heard is as
// setAgentsAt has it.
func (n *Node) agyScan(v panes.View, m map[string]host.Agent, heard map[string]bool) panes.AgyScan {
	rows, own, restarting := map[string]panes.AgyRow{}, map[string]bool{}, map[string]bool{}
	for id, a := range m {
		if a.Agent == agyAgent {
			rows[id] = panebind.PaneRow(a)
			own[a.PaneID] = own[a.PaneID] || id == otherSession(a)
		}
	}
	for pane := range v.AgyClearedPanes() {
		restarting[pane] = n.switching().UnderWay(otherSession(host.Agent{Agent: agyAgent, PaneID: pane}))
	}
	return panes.NewAgyScan(rows, own, heard, restarting, time.Now())
}

// ProcessSession skips process I/O on hosts that did not answer this survey.
func (c claudeCLI) ProcessSession(pane string, probe bool, byPID map[int]string) string {
	if probe {
		return c.n.sessionFromProcessIn(pane, byPID)
	}
	return c.n.sessionFromKnownProcessIn(pane, byPID)
}
func (c claudeCLI) DefaultHost() string { return c.n.engineChoice().Default }
