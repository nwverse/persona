package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The todos and the machines' session lists (sessions.changed, docs/assistant/todos.md "Whole-project linking and automatic linking", "Following spawned agents", "herdr marks and reconciling"): an online agent in a workspace linked to a todo, or spawned by an agent of one, joins it; the herdr panes of the agents that work for open todos carry the persona_todo marks (the node keeps them, todo.sync_session_tokens); the links keep the agents' titles and start errors for when they are gone from the lists. And what the hub shows of the todos: the report in the snapshot (TodoReport).

// Node methods the todos call through device.call.
const (
	deviceTodoTokens = "todo.sync_session_tokens" // {tokens: {session_id: {name: value}}} → {}
	// {session_id, close_terminal: true} → {closed}: the user's "Archive and close" (agent_archive_close.go); without close_terminal a node since #4754 only stops the agent.
	deviceSessionRetire = "session.retire"
	// {session_id, close_terminal: true, expected_rev, has_expected_rev, expected_updated_at, expected_pane_id} → {closed, guard_verified: true}: guarded idle terminal close (agent_archive_idle.go, node retire.go). Older nodes reject it with "unknown method" rather than executing an unguarded close.
	deviceSessionRetireGuarded = "session.retire_guarded"
	// {session_id, retire?} → {stopped}: the agent quits, its terminal stays (tasks_close.go, tasks_idle.go, supervise_leader.go; node retire.go). A node before #4754 does not know it: a refusal, nothing closed.
	deviceSessionStop = "session.stop"
)

// todosSessionsChanged: machine's node sent its session list.
func (s *Service) todosSessionsChanged(ctx context.Context, d DeviceSessions) {
	if !s.todosLoaded() { // read with the first snapshot; not on every list while the store can't be read
		return
	}
	s.moveSwitchedLinks(ctx, d.MachineID, d.Sessions)
	if s.autoLinkTodos(d.MachineID, d.Sessions, ctx) {
		s.linksChanged(ctx)
		s.todosChanged(ctx)
	}
	s.updateTodoAgentSnapshots(ctx, d.MachineID, d.Sessions)
	s.drainStoppedWorkspaceHolders(ctx, d.MachineID, d.Sessions)
	s.book().ReconcileTokens(d.MachineID, d.Connected, tokens.Rows(d.Sessions))
}

// moveSwitchedLinks moves a to-do's link to the session its conversation runs in after a switch to the other engine
// (taskapp.SwitchedLink, #34362): that session is linked with the source of the one it left, which is released into
// the to-do's history. The new link is written first, so a failure in between leaves the to-do with its Agent, and
// the next list releases what is left. Each write asks again with the write lock held: a link or a removal the user
// made since the list was read stands, and the old link is then kept.
func (s *Service) moveSwitchedLinks(ctx context.Context, machine string, sessions []proto.Session) {
	for _, c := range sessions {
		if len(c.EngineHistory()) == 0 {
			continue
		}
		from, id, link, old, found := s.book().SwitchedLink(machine, c, sessions)
		if !found {
			continue
		}
		still := func(wantLink bool) func() bool {
			return func() bool {
				return s.book().SwitchedLinkStill(machine, c, sessions, from, id, wantLink)
			}
		}
		var err error
		if link {
			err = s.linkTodoAgentMembership(ctx, id, machine, c.SessionID, taskapp.AgentTitle(c.Title), c.Cwd, c.Agent, "", old.Source, old.Via, todoAgentLinkMode{still: still(true)})
		}
		if err == nil {
			err = s.releaseStoppedAgents(ctx, id, []todobook.TodoAgent{old}, still(false))
		}
		s.logf("todos: %s follows its conversation from %s to %s on %s after an engine switch (relinked=%v, err=%v)", id, from, c.SessionID, machine, link, err)
	}
}

// linkDelayedDoneCreation handles a session whose persisted creation id names a card closed after its start outcome became unknown. It is not a general done-card auto-link: only that exact identity qualifies, prior/dismissed links are left alone, and the session does not fall through to workspace or chat adoption. handled means the done identity was recognized (including an already linked session), so the ordinary open-todo passes must skip it; linked reports a new retained link whose change notifications the outer autoLinkTodos caller publishes with the others.
func (s *Service) linkDelayedDoneCreation(machine string, c proto.Session, creationID, startError string, run *db.TodoRun) (handled, linked bool) {
	req := s.agentLinkRequest(context.Background(), creationID, machine, c.SessionID, c.Title, c.Cwd, c.Agent, startError, "assistant_start", creationID, todoAgentLinkMode{allowDone: true, recoverStartFailed: startError == ""})
	result, err := s.book().RunLateCreation(req, run)
	if !result.Handled {
		return false, false
	}
	if result.RecoveredFailed {
		s.resolveCard(taskFailedCardID(creationID))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err != nil {
		s.logf("todos: delayed creation-id link %s on %s/%s: %v", creationID, machine, c.SessionID, err)
	} else {
		s.confirmPendingPlacement(ctx, creationID, machine, c.SessionID)
	}
	// The exact done identity is confirmed on every handled path, not only after insertion. The provisional unknown result is stale even when membership was already present, dismissed, or guarded by a newer manual choice (#5732).
	s.retractStartUnknown(ctx, creationID)
	return true, result.Linked
}

// autoLinkTodos links the online agents of machine that join a todo on their own: spawned by an agent of an open todo
// (persona_from, the session's spawn_from), or in a workspace linked to one; never one that works for another todo
// now, or that was ever on the todo (dismissed included). When todos.soft_binding is enabled, external sessions that
// declared free/unbound mode (such as free Orca /lead sessions) are not hijacked by automatic linking. Open-todo links
// are memory first, so the report says them at once, then go to the store and are undone when it fails; the delayed
// done-creation path above uses the direct durable write shared with the immediate start confirmations. True when any
// was linked, so the caller publishes every change.
func (s *Service) autoLinkTodos(machine string, sessions []proto.Session, contexts ...context.Context) bool {
	ctx := context.Background()
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	softBinding := s.todosConfig(ctx).SoftBindingOn()
	startErrors := s.startErrorsOf(machine, sessions)
	doneCreations := map[[2]string]bool{}
	creationRuns := map[[2]string]*db.TodoRun{}
	doneLinked := false
	for _, c := range sessions {
		if c.Status == proto.StatusOffline {
			continue
		}
		if creationID := c.CreationID(); creationID != "" {
			key := [2]string{machine, c.SessionID}
			run, loaded := s.stages().CreationRun(creationID)
			if !loaded {
				doneCreations[key] = true // retry this identity once its saved proof can be read
				continue
			}
			handled, linked := s.linkDelayedDoneCreation(machine, c, creationID, startErrors.of(c), run)
			doneCreations[key], creationRuns[key] = handled, run
			doneLinked = doneLinked || linked
		}
	}

	skipFree := make(map[[2]string]bool)
	spaceKeys := make(map[[2]string]string)
	for _, c := range sessions {
		if c.Status == proto.StatusOffline {
			continue
		}
		key := [2]string{machine, c.SessionID}
		if softBinding && isFreeExternalSession(c) {
			skipFree[key] = true
		}
		spaceKeys[key] = sessionSpaceKey(machine, c)
	}
	pending := s.book().DiscoverLinks(todobook.NewDiscoverLinkInput(todobook.WithDiscoverLinkInputMachine(machine), todobook.WithDiscoverLinkInputSessions(sessions), todobook.WithDiscoverLinkInputStartErrors(startErrors), todobook.WithDiscoverLinkInputDoneCreations(doneCreations), todobook.WithDiscoverLinkInputCreationRuns(creationRuns), todobook.WithDiscoverLinkInputSpaceKeys(spaceKeys), todobook.WithDiscoverLinkInputSkipFree(skipFree), todobook.WithDiscoverLinkInputIdleFence(s.idleCloseFenceActive), todobook.WithDiscoverLinkInputLocalRevisions(s.todoDB() == nil), todobook.WithDiscoverLinkInputRecordRound(func(todoID string, c proto.Session, at, was time.Time, started bool) {
		s.tasks.rounds.Linked(todoID, c, at, was, started)
	})),
	)

	if len(pending) > 0 {
		if st := s.todoDB(); st != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				undone := false
				for i := range pending {
					item := &pending[i]
					inserted, rolledBack, err := s.book().PersistDiscoveredLink(ctx, item, func() (bool, []string, error) {
						inserted, released, err := st.AutoLinkUnlinkedTodoAgent(ctx, item.TodoID, item.MachineID, item.SessionID, item.Title, item.Cwd,
							item.Agent, item.StartError, item.Source, item.Via, item.LinkedAt, item.Run)
						return inserted, released, err
					}, func(ctx context.Context, ids []string) map[string]int64 {
						return records.LinkRevisions(ctx, s.store(), ids)
					})
					if err != nil || !inserted {
						// The store has it otherwise (an error, a row memory did not know of: one just dismissed, or a link by
						// hand since). A move or unlink that removed the pending link first needs no word.
						if !errors.Is(err, todobook.ErrLinksChanged) {
							s.logf("todos: auto-link %s on %s/%s not kept (rolling back): %v", item.TodoID, item.MachineID, item.SessionID, err)
						}
						if rolledBack {
							undone = true
						}
						continue
					}
					s.markRound(ctx, item.TodoID, time.Time{})
					if item.Source == "assistant_start" {
						s.confirmPendingPlacement(ctx, item.TodoID, item.MachineID, item.SessionID)
						s.retractStartUnknown(ctx, item.TodoID)
					}
				}
				if undone {
					s.linksChanged(ctx)
					s.todosChanged(ctx)
				}
			}()
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for _, item := range pending {
				if s.markRound(ctx, item.TodoID, time.Time{}); item.Source == "assistant_start" {
					s.confirmPendingPlacement(ctx, item.TodoID, item.MachineID, item.SessionID)
					s.retractStartUnknown(ctx, item.TodoID)
				}
			}
		}
	}
	if doneLinked || len(pending) > 0 {
		// The automatic SpawnFrom/membership link changes card ownership exactly like the manual link: advance the
		// generation so an in-flight gone-reviewer migration re-resolves instead of committing a stale route.
		s.fleet.cards.ChangeOwnership()
	}
	return doneLinked || len(pending) > 0
}

// isFreeExternalSession reports whether c is an external session that declared free/unbound mode (e.g. an external
// Orca /lead session not started by Persona and not explicitly spawned from a todo), which soft_binding leaves alone
// during automatic linking. Explicit user-initiated space linking deliberately does not use this predicate.
func isFreeExternalSession(c proto.Session) bool {
	switch strings.ToLower(strings.TrimSpace(c.Origin)) {
	case "free", "unbound", "standalone":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(c.SpawnFrom)) {
	case "none", "free", "unbound", "standalone":
		return true
	}
	if c.StartedByPersona || strings.Contains(c.SpawnFrom, "@") || c.CreationID() != "" {
		return false
	}
	if c.Host == host.Orca || c.SpaceKind == host.Orca || host.ParsePane(c.PaneID).Kind == host.Orca {
		return true
	}
	for _, s := range []string{c.Title, c.SlotName, c.AgentName} {
		if hasLeadSessionMarker(s) {
			return true
		}
	}
	return false
}

// hasLeadSessionMarker recognizes a standalone /lead token or a [Lead] prefix. Matching only the prefix of
// /leaderboard or /leads would treat ordinary sessions as free external lead sessions.
func hasLeadSessionMarker(value string) bool {
	s := strings.ToLower(strings.TrimSpace(value))
	if strings.HasPrefix(s, "[lead]") {
		return true
	}
	for start := 0; start < len(s); {
		rel := strings.Index(s[start:], "/lead")
		if rel < 0 {
			return false
		}
		i := start + rel
		end := i + len("/lead")
		beforeOK := i == 0 || !isLeadWordByte(s[i-1])
		afterOK := end == len(s) || !isLeadWordByte(s[end])
		if beforeOK && afterOK {
			return true
		}
		start = i + 1
	}
	return false
}

func isLeadWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

// updateTodoAgentSnapshots keeps the title and start error of the agents that work for todos as their sessions now
// say (written in the background, once per agent at a time).
func (s *Service) updateTodoAgentSnapshots(ctx context.Context, machine string, list []proto.Session) {
	startErrors := s.startErrorsOf(machine, list)
	updates := s.book().PrepareAgentSnapshots(machine, list, startErrors)
	if len(updates) == 0 {
		return
	}
	st := s.todoDB()
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		changed := false
		for _, item := range updates {
			var err error
			if st != nil {
				err = st.UpdateTodoAgentSnapshot(ctx, machine, item.SessionID, item.Title, item.StartError)
			}
			if s.book().FinishAgentSnapshot(machine, item.SessionID, item.Title, item.StartError, err) {
				changed = true
			} else if err != nil {
				s.logf("todos: snapshot update %s/%s failed: %v", machine, item.SessionID, err)
			}
		}
		if changed {
			s.todosChanged(ctx)
		}
	}()
}

// ---- the herdr marks ----

// todoTokenSessions reads a live list when reconnect did not supply one. Display rows may still be from the
// previous connection and cannot establish that the returning node has no panes to mark.
func (s *Service) todoTokenSessions(ctx context.Context, machine string, connected time.Time) ([]proto.Session, error) {
	if connected.IsZero() {
		return s.sessions(ctx, machine)
	}
	var got struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := s.nodeCall(ctx, machine, DeviceSessionsList, map[string]any{}, &got); err != nil {
		return nil, err
	}
	return s.deletionRows(ctx, machine, got.Sessions, false), nil
}

// syncLinkedTodoTokens: the links changed: the machines whose agents' links look different from the last time get
// their marks again.
func (s *Service) syncLinkedTodoTokens() {
	s.book().SyncLinkedTokens()
}

// wireTokenSync binds the token-sync owner to the service's context, session list, expected-tokens and node send.
// start launches each reconcile loop; production uses a plain goroutine, test fixtures count loops with a WaitGroup.
// The launcher is retained so a cold book rebuild (restart tests) binds the same owner again.
func (s *Service) wireTokenSync(start func(func())) {
	s.bindBookTokens(s.book(), start)
}

// bindBookTokens attaches the token-sync owner to one book instance, defaulting to plain goroutines before New wires
// its launcher.
func (s *Service) bindBookTokens(b *todobook.Book, start func(func())) {
	b.WireTokens(s.newTokenSync(start))
}

func (s *Service) newTokenSync(start func(func())) *tokens.Sync {
	if start == nil {
		start = func(run func()) { go run() }
	}
	return tokens.New(
		func() context.Context { return s.runCtx() },
		s.todoTokenSessions,
		s.expectedTodoTokens,
		func(ctx context.Context, machine string, expected map[string]map[string]string) error {
			return s.call(ctx, machine, deviceTodoTokens, map[string]any{"tokens": expected}, nil)
		},
		s.logf,
		start,
	)
}

// expectedTodoTokens are the marks of machine's online herdr panes whose agents work for open todos, by session id
// (#873).
func (s *Service) expectedTodoTokens(machine string, list []tokens.Row) map[string]map[string]string {
	return s.book().ExpectedTokens(machine, list)
}

// ---- what the hub shows ----

// todoReport is the report for the snapshot; nil when the todos can't be read.
func (s *Service) todoReport(ctx context.Context) *TodoReport {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	return s.loadedTodoReport()
}

// loadedTodoReport is todoReport without loading: nil while the to-dos are not loaded (the snapshot's, under a lock a
// load's hooks would take again).
func (s *Service) loadedTodoReport() *TodoReport {
	now := time.Now()
	origins := s.book().OriginWork(now, s.briefingHolds, s.tasks.starts.InFlight) // before the book read lock (#39237)
	report, loaded := s.book().LoadedReport(now, origins,
		func() (uint64, map[[2]string]bool) {
			return s.sessionReviewComp().ReviewerKeys(context.Background())
		},
		func() ([2]string, bool) {
			cfg, ok := s.cachedSettingsRead()
			if !ok || cfg.Main == "" {
				return [2]string{}, false
			}
			return [2]string{s.canonical(cfg.mainRouteMachine()), cfg.Main}, true
		})
	if !loaded {
		return nil
	}
	return report
}

// originWorkChanged reports whether the current todo-only conversation work differs from the last published report.
func (s *Service) originWorkChanged() bool {
	next := s.book().OriginWork(time.Now(), s.briefingHolds, s.tasks.starts.InFlight)
	r := &s.fleet.rep
	r.mu.RLock()
	old := r.originWork
	r.mu.RUnlock()
	return !fleetinventory.SameOriginWork(old, next)
}

// sessionStartErrors are the start_error of a session list's coded refusals as the apps get them (decorateInventory),
// by session: the hub's sentence in the user's language, naming the machine (#1642). A todo's agent keeps the same.
type sessionStartErrors map[string]string

// of is c's start_error: its sentence when it has one, else the node's text.
func (e sessionStartErrors) of(c proto.Session) string {
	if text, ok := e[c.SessionID]; ok {
		return text
	}
	return c.StartError
}

// startErrorsOf words list's coded refusals on machine (nil: none has one). Before any lock: it reads the settings.
func (s *Service) startErrorsOf(machine string, list []proto.Session) sessionStartErrors {
	var out sessionStartErrors
	var lang i18n.Lang
	for _, c := range list {
		if c.StartErrorCode == "" {
			continue
		}
		if out == nil {
			out, lang = sessionStartErrors{}, s.lang(context.Background())
		}
		out[c.SessionID] = startfailure.Text(lang, s.machineName(machine), c)
	}
	return out
}
