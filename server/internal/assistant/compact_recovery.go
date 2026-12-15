package assistant

import (
	"context"
	"fmt"

	"io"
	"os"
	"slices"

	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const compactRecoveryBytes = 6 * 1024

type compactRecoveryData = prompts.CompactRecovery

func recoveryTodoInScope(t Todo, session string, main bool) bool {
	return main || t.Origin == session || t.Supervision != nil && t.Supervision.Supervisor == session
}

// compactRecoverySource reads only records in this managed conversation's scope. Agent outcomes are deliberately
// excluded from user decisions. Thread/card/manual choices retain their own durable provenance.
func (s *Service) compactRecoverySource(ctx context.Context, p ContextParams) compactRecoveryData {
	var out compactRecoveryData
	if p.SessionID == "" || len(p.RecoveryID) > 128 {
		return out
	}
	cfg := s.settings(ctx)
	main := cfg.Main == p.SessionID && cfg.mainRouteMachine() == p.MachineID
	leader := s.runtimeLeadEligible(ctx, p.SessionID) && s.sameMachine(p.MachineID, s.directionMachine(ctx, cfg, p.SessionID))
	loadErr := s.ensureTodosLoaded(ctx)
	worker, isWorker := s.openTodoOfAgent(p.MachineID, p.SessionID)
	// The owner's other conversations read their own scope, as a leader does, once the budget admits them (#24669).
	if !main && !leader && !isWorker && s.compactRecoveryBudget(ctx, p) == 0 {
		return out
	}
	var todos []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {

		if isWorker && t.ID == worker.ID || !isWorker && recoveryTodoInScope(*t, p.SessionID, main) {
			todos = append(todos, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	hidden := s.privateSeats(ctx, p.SessionID)
	todos = slices.DeleteFunc(todos, func(t Todo) bool {
		return hidden[t.Origin] || hidden[t.DirectionID] || hidden[t.ConversationID] || t.Supervision != nil && hidden[t.Supervision.Supervisor]
	})
	slices.SortFunc(todos, func(a, b Todo) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	waits := truth.Read(ctx, waitHost{s, todos, p.MachineID, p.SessionID, loadErr})
	waits.Apply(&out)
	slugs := []string{}
	lead := p.SessionID
	if isWorker {
		if id, _, ok := s.directionForTodo(ctx, worker); ok {
			lead = id
		}
	}
	if d := s.directionOf(lead); d != nil && d.EndedAt == nil {
		for _, line := range strings.Split(d.Notes, "\n") {
			out.Rules = append(out.Rules, prompts.RecoveryEntry{Source: "direction/" + lead + "/notes", Text: line})
		}
		if d.Project != "" {
			slugs = append(slugs, d.Project)
		}
	}
	if (main || leader) && cfg.workGuideOn() {
		out.Rules = append(out.Rules, prompts.RecoveryEntry{
			Source: "protocol/persona-work",
			Text:   segmentrotate.DefaultWorkGuideProtocolSummary(answerLanguage(s.hello(ctx).Locale)),
		})
	}
	// Keep the notes whole so a prepared recovery can use the setting in effect when it renders.
	out.About = s.notes(ctx)
	var decisions []db.TodoDecisionRow
	recentStore, bulk := s.todoDB().(interface {
		TodoDecisionsSince(context.Context, time.Time) ([]db.TodoDecisionRow, error)
	})
	scope := map[string]bool{}
	for _, t := range todos {
		if isAskTodo(t.ID) {
			continue
		}
		scope[t.ID] = true
		if t.DoneAt == nil && t.CancelledAt == nil {
			state := fmt.Sprintf("%s\nstage=%s", t.Title, t.Stage)
			if t.Supervision != nil {
				state += "\ndone_when: " + strings.Join(t.Supervision.DoneWhen, "; ") + "\nstate=" + t.Supervision.State
			}
			for _, a := range t.Agents {
				state += fmt.Sprintf("\nsession=%s/%s", a.MachineID, a.SessionID)
			}
			if notes := truth.Notes(t.Notes); notes != "" {
				state += "\n" + notes
			}
			out.Active = append(out.Active, prompts.RecoveryEntry{Source: "todo/" + t.ID, Text: state})
			if t.Project != "" && !slices.Contains(slugs, t.Project) {
				slugs = append(slugs, t.Project)
			}
		}
		if st := s.todoDB(); st != nil && (isWorker || !bulk) {
			rows, err := st.ListTodoDecisions(ctx, t.ID, false)
			if err != nil {
				s.logf("compact recovery: decisions unavailable for %s", t.ID)
				continue
			}
			for _, r := range rows {
				if isWorker || !r.CreatedAt.Before(time.Now().AddDate(0, 0, -7)) {
					decisions = append(decisions, r)
				}
			}
		}
	}
	if bulk && !isWorker {
		rows, err := recentStore.TodoDecisionsSince(ctx, time.Now().AddDate(0, 0, -7))
		if err == nil {
			for _, r := range rows {
				if scope[r.TodoID] {
					decisions = append(decisions, r)
				}
			}
		} else {
			s.logf("compact recovery: recent decisions unavailable")
		}
	}
	slices.SortFunc(decisions, func(a, b db.TodoDecisionRow) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	seenDecisions := map[string]bool{}
	for _, r := range decisions {
		if r.SupersededBy != "" || r.Source != db.DecisionManual && r.Source != db.DecisionThread && r.Source != db.DecisionCard {
			continue
		}
		seenDecisions[normalizeMemoryLine(r.Choice)] = true
		out.Decisions = append(out.Decisions, prompts.RecoveryEntry{
			Source: fmt.Sprintf("todo/%s/decision/%s source=%s %s/%s/%s at=%s", r.TodoID, r.ID, r.Source, r.SourceMachine, r.SourceSession, r.SourceMessage, r.CreatedAt.Format(time.RFC3339)),
			Text:   r.Choice,
		})
	}
	if !isWorker {
		projectSlug := ""
		if leader {
			projectSlug, _ = s.leaderBoundProject(ctx, p.SessionID)
		}
		for _, entry := range s.scopedLedgerUserDecisions(ctx, p.MachineID, p.SessionID, main, projectSlug, leaderDecisionsMax) {
			if norm := normalizeMemoryLine(entry.Text); norm != "" && !seenDecisions[norm] {
				seenDecisions[norm] = true
				out.Decisions = append(out.Decisions, entry)
			}
		}
	}
	if leader {
		if _, projectEntries := s.leaderProjectMemoryEntries(ctx, p.MachineID, p.SessionID); len(projectEntries) > 0 {
			out.State = append(out.State, projectEntries...)
		}
		if _, kbEntries := s.leaderKBMemoryEntries(ctx, p.MachineID, p.SessionID); len(kbEntries) > 0 {
			out.State = append(out.State, kbEntries...)
		}
	}
	if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
		for _, slug := range slugs {
			project := e.FindProject(slug)
			if project == nil || !project.Live() {
				continue
			}
			state := e.Store.ProjectSummary(project.Slug, 2000)
			source := "project/" + project.Slug + "/summary.md"
			// STATE is optional in existing projects; never follow arbitrary paths supplied by a session.
			if f, err := os.Open(e.Store.Path(kb.KindProject, project.Slug, "STATE.md")); err == nil {
				info, statErr := f.Stat()
				raw, readErr := io.ReadAll(io.LimitReader(f, 8192))
				_ = f.Close()
				if readErr == nil && statErr == nil {
					out.Legacy = append(out.Legacy, prompts.RecoveryEntry{Source: "project/" + project.Slug + "/STATE.md mtime=" + info.ModTime().UTC().Format(time.RFC3339), Text: strings.ToValidUTF8(string(raw), "")})
				}
			}
			if state == "" {
				state = project.OneLine
			}
			out.State = append(out.State, prompts.RecoveryEntry{Source: source, Text: state})
		}
	}
	out.Pins = s.compactRecoveryPins(ctx, p)
	if ctx.Err() != nil {
		out.Unknown = "timeout"
	}
	return out
}

// Platform-owned roles and the owner's other Assistant conversations (not guests) get recovery. A machine/session
// pair must match the recorded owner.
func (s *Service) compactRecoveryBudget(ctx context.Context, p ContextParams) int {
	if p.SessionID == "" || len(p.RecoveryID) > 128 {
		return 0
	}
	cfg := s.settings(ctx)
	if cfg.Main == p.SessionID && cfg.mainRouteMachine() == p.MachineID {
		return compactRecoveryBytes
	}
	if s.runtimeLeadEligible(ctx, p.SessionID) && s.sameMachine(p.MachineID, s.directionMachine(ctx, cfg, p.SessionID)) {
		return compactRecoveryBytes
	}
	if s.ensureTodosLoaded(ctx) == nil {
		if _, ok := s.openTodoOfAgent(p.MachineID, p.SessionID); ok {
			return 3 * 1024
		}
	}
	if p.MachineID == cfg.MachineID && !s.isGuest(ctx, p.MachineID, p.SessionID) {
		if c, ok := s.session(ctx, p.MachineID, p.SessionID); ok && c.Assistant {
			return compactRecoveryBytes
		}
	}
	return 0
}

// Cache source records ahead of a native mid-turn hook. Cached data carries no checkpoint or authorization.
type compactRecoveryCache struct {
	mu      sync.Mutex
	entries map[[2]string]compactRecoveryCached
	busy    map[[2]string]bool
}
type compactRecoveryCached struct {
	data  compactRecoveryData
	at    time.Time
	epoch int64
}

func (s *Service) prepareCompactRecovery(ctx context.Context, p ContextParams) {
	if s.isGuest(ctx, p.MachineID, p.SessionID) || s.compactRecoveryBudget(ctx, p) == 0 {
		return
	}
	key := [2]string{p.MachineID, p.SessionID}
	caller, _ := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated)
	c := &s.compactRecovery
	c.mu.Lock()
	if c.busy[key] {
		c.mu.Unlock()
		return
	}
	if c.busy == nil {
		c.busy = map[[2]string]bool{}
	}
	c.busy[key] = true
	c.mu.Unlock()
	go func() {
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		data := s.compactRecoverySource(readCtx, p)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.busy, key)
		if readCtx.Err() != nil {
			data.Unknown = "timeout"
		}
		if c.entries == nil || len(c.entries) >= 512 {
			c.entries = map[[2]string]compactRecoveryCached{}
		}
		c.entries[key] = compactRecoveryCached{data: data, at: time.Now(), epoch: caller.Epoch}
	}()
}

func (s *Service) compactRecoveryContext(ctx context.Context, p ContextParams) ContextResult {
	if p.RecoveryID == "" || s.schedule().CleanRoundSession(p.SessionID) || s.isGuest(ctx, p.MachineID, p.SessionID) {
		return ContextResult{}
	}
	budget := s.compactRecoveryBudget(ctx, p)
	if budget == 0 {
		return ContextResult{}
	}
	var data compactRecoveryData
	cached := false
	if p.RecoveryOnly {
		c := &s.compactRecovery
		c.mu.Lock()
		entry, ok := c.entries[[2]string{p.MachineID, p.SessionID}]
		c.mu.Unlock()
		caller, _ := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated)
		if ok && entry.epoch == caller.Epoch && time.Since(entry.at) < 2*time.Minute {
			data = entry.data
			cached = true
		}
	}
	if !cached {
		data = s.compactRecoverySource(ctx, p)
	} else if pins := s.compactRecoveryPins(ctx, p); len(pins) > 0 {
		data.Pins = pins
	}
	if p.RecoveryOnly {
		if entry, ok := s.topics().RecoveryEntry(ctx, p); ok {
			state := make([]prompts.RecoveryEntry, 0, len(data.State)+1)
			state = append(state, entry)
			state = append(state, data.State...)
			data.State = state
		}
	}
	return ContextResult{RecoveryID: p.RecoveryID, Recovery: truth.Assemble(answerLanguage(s.hello(ctx).Locale), p.RecoveryID, data, budget, s.promptContextDedupOn(ctx))}
}

func (s *Service) compactRecoveryPins(ctx context.Context, p ContextParams) []prompts.RecoveryEntry {
	var pins []prompts.RecoveryEntry
	// Recent user inputs are pins, not inferred decisions. Exclude native senders as well as injected provenance.
	var recent struct {
		Items []proto.Item `json:"items"`
	}
	readCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if s.call(readCtx, p.MachineID, DeviceSessionItems, map[string]any{"session_id": p.SessionID, "turns": 4}, &recent) == nil {
		for i := len(recent.Items) - 1; i >= 0 && len(pins) < 3; i-- {
			it := recent.Items[i]
			if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || it.FullSize > 0 || it.Stored != nil || prompts.ItemSource(it) != nil || contextTagRe.MatchString(it.Text) || slashCommandRe.MatchString(strings.TrimSpace(it.Text)) {
				continue
			}
			pins = append(pins, prompts.RecoveryEntry{Source: fmt.Sprintf("session/%s/%s/item/%s seq=%d", p.MachineID, p.SessionID, it.ID, it.Seq), Text: it.Text})
		}
	}
	return pins
}

type waitHost struct {
	s            *Service
	todos        []Todo
	machine, sid string
	loadErr      error
}

func (h waitHost) ReadWaits(ctx context.Context, p *truth.Projection) {
	s := h.s
	if h.loadErr != nil {
		p.Missing("todos")
	}
	s.askTodos.Lock()
	if !s.loadAskTodosLocked(ctx) {
		p.Missing("questions")
	}
	questions := slices.Clone(s.askTodos.List())
	s.askTodos.Unlock()
	open := map[string]bool{}
	lists := machineSessions{}
	refs := map[a2aRef]string{{h.machine, h.sid}: h.sid}
	s.accept.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		p.Missing("acceptance")
	}
	s.accept.mu.Unlock()
	for _, t := range h.todos {
		if ctx.Err() != nil {
			return
		}
		if t.CancelledAt != nil {
			continue
		}
		if stops, retry := s.cardlessAskStops(t, true); retry {
			p.Missing("acceptance")
		} else if stops {
			a, ok := s.askCopy(t.ID)
			if !ok {
				p.Missing("acceptance")
			} else {
				p.Acceptance(t.ID, decideAsk(&a), a.ForBriefing)
			}
		}
		if t.DoneAt != nil {
			continue
		}
		open[t.ID] = true
		if t.Origin != "" && currentDelivery(t).waitsForOwner() {
			p.Approval(t.ID)
		}
		agents := s.taskAgentsIn(ctx, t, lists)
		if !cardlessAgentsReachable(t, lists) {
			p.Missing("agents")
		}
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				refs[a2aRef{a.MachineID, a.SessionID}] = t.ID
			}
		}
		for _, c := range agents {
			group := snapshotAgentGroup(c, time.Now())
			p.Worker(t.ID, c, group == snapshotAgentAwaiting, group == snapshotAgentUnread)
		}
	}
	for _, a := range askround.SnapshotLines(questions, time.UTC, time.Now(), len(questions), func(id string) bool { return open[id] }, func(askTodo) bool { return false }) {
		p.Ask(a.TodoID)
	}
	main := s.settings(ctx).Main
	if main != "" {
		items, plans, err := s.feed(ctx, main, time.Now().Add(-7*24*time.Hour))
		if err != nil {
			p.Missing("plans")
		}
		for _, it := range items {
			if it.Kind == feedPlan && plans[it.Ref] == nil {
				p.Missing("plans")
			}
		}
		for _, plan := range plans {
			if plan.State == planOpen && (plan.Conversation == h.sid || slices.Contains(planSnapshotRow(plan, time.UTC).Supervisors, h.sid)) {
				p.Plan(plan.ID)
			}
		}
	}
	st, err := s.a2aStore()
	if err != nil {
		p.Missing("a2a")
		return
	}
	for ref, id := range refs {
		if ref.Machine == "" || ref.Session == "" {
			p.Missing("a2a")
			continue
		}
		for _, state := range []string{"input_required", "auth_required"} {
			rows, err := st.A2AList(ctx, a2aSessionCaller(ref).Owner, ref.Machine, ref.Session, "", state, "", true, nil, 101)
			if err != nil || len(rows) >= 101 {
				p.Missing("a2a")
			}
			for _, r := range rows {
				p.A2A(id, r.State)
			}
		}
	}
}
