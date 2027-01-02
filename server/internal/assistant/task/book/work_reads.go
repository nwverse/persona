package book

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/codexgoal"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// DirectionSlots returns one active agent per non-idle task supervised by direction.
func (b *Book) DirectionSlots(direction string) []SessionRef {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]SessionRef, 0)
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() || t.Supervision == nil || t.Supervision.Supervisor != direction || DirectionIdle(t) {
			continue
		}
		for _, a := range t.Agents {
			if a.Active() {
				out = append(out, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
				break
			}
		}
	}
	return out
}

// GroupSlots returns active agents by task for admission counting.
func (b *Book) GroupSlots() map[string][]TodoAgent {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make(map[string][]TodoAgent)
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() || DirectionIdle(t) {
			continue
		}
		var agents []TodoAgent
		for _, a := range t.Agents {
			if a.Active() {
				agents = append(agents, a)
			}
		}
		if len(agents) > 0 {
			out[t.ID] = agents
		}
	}
	return out
}

type sourceTodoStore interface {
	GetTodo(ctx context.Context, id string) (*db.TodoRow, error)
}

// PublishSourceRow reloads the committed source row and inserts it when absent while holding the write sequence.
func (b *Book) PublishSourceRow(ctx context.Context, row db.TodoRow, store sourceTodoStore) error {
	b.writing.Lock()
	defer b.writing.Unlock()
	current, err := store.GetTodo(ctx, row.ID)
	if err != nil {
		return err
	}
	b.mu.Lock()
	if b.rows[row.ID] == nil {
		b.addRowLocked(ctx, *current)
	}
	b.mu.Unlock()
	return nil
}

type resumeAgentReleaser interface {
	ReleaseTodoAgent(ctx context.Context, todoID, machineID, sessionID string, at time.Time) error
}

// RollbackResume releases the session link created by a failed resume send and removes it from the active index.
func (b *Book) RollbackResume(ctx context.Context, todoID, machineID, sessionID string, linkedAt []time.Time, store any) (bool, error) {
	now := b.cfg.now().UTC()
	b.writing.Lock()
	if len(linkedAt) > 0 {
		b.mu.RLock()
		t := b.rows[todoID]
		matched := t != nil && agentdelivery.HasLinkGeneration(t.Agents, linkedAt[0], func(a TodoAgent) (time.Time, bool) {
			return a.LinkedAt, a.MachineID == machineID && a.SessionID == sessionID && a.Active()
		})
		b.mu.RUnlock()
		if !matched {
			b.writing.Unlock()
			return false, nil
		}
	}
	if releaser, ok := store.(resumeAgentReleaser); ok {
		if err := releaser.ReleaseTodoAgent(ctx, todoID, machineID, sessionID, now); err != nil {
			b.writing.Unlock()
			if b.cfg.logf != nil {
				b.cfg.logf("resume todo %s: rollback release: %v", todoID, err)
			}
			return false, err
		}
	}
	b.mu.Lock()
	if t, ok := b.rows[todoID]; ok {
		for i := range t.Agents {
			if t.Agents[i].MachineID == machineID && t.Agents[i].SessionID == sessionID && t.Agents[i].ReleasedAt == nil {
				t.Agents[i].ReleasedAt, t.UpdatedAt = &now, now
			}
		}
	}
	key := [2]string{machineID, sessionID}
	if b.activeBySession[key] == todoID {
		delete(b.activeBySession, key)
	}
	b.unlockMutated(todoID)
	b.writing.Unlock()
	return true, nil
}

// VerifyAnswerRelink checks the current row and every other row holding the decision session.
func (b *Book) VerifyAnswerRelink(todoID, machineID, sessionID string, addresses []string, want TodoAgent) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	cur := b.rows[todoID]
	var curLinks []TodoAgent
	if cur != nil {
		curLinks = cur.Agents
	}
	return agentdelivery.VerifyRelinkGeneration(machineID, sessionID, addresses, want.MachineID, want.SessionID, cur != nil, cur != nil && cur.DoneAt != nil,
		curLinks, want.LinkedAt, want.ReleasedAt, want.DismissedAt, func(v func(bool, []TodoAgent) bool) {
			for otherID, other := range b.rows {
				if otherID == todoID {
					continue
				}
				if !v(other.DoneAt == nil, other.Agents) {
					return
				}
			}
		}, todoLinkMeta)
}

func todoLinkMeta(a TodoAgent) (string, string, time.Time, *time.Time, *time.Time) {
	return a.MachineID, a.SessionID, a.LinkedAt, a.ReleasedAt, a.DismissedAt
}

func GoalWaitGeneration(t Todo) (bool, string) {
	var parkAt time.Time
	parked := false
	if p := t.Supervision.Parking(); p != nil {
		parked, parkAt = true, p.At
	}
	return codexgoal.WaitGeneration(t.DoneAt != nil, parked, parkAt,
		t.Phase == assistantwire.TaskPhaseWaiting, t.WaitState)
}

// GoalWait combines the supplied task's wait generation with every other open task linked to the same session.
func (b *Book) GoalWait(t Todo, machine, session string, canonical func(string) string) (bool, string) {
	var waits codexgoal.SessionWaits
	if t.DoneAt == nil {
		waits.Add(GoalWaitGeneration(t))
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, o := range b.rows {
		if o.ID != t.ID && o.DoneAt == nil && slices.ContainsFunc(o.Agents, func(a TodoAgent) bool {
			return a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil && canonical(a.MachineID) == machine
		}) {
			waits.Add(GoalWaitGeneration(*o))
		}
	}
	return waits.Wait()
}

// GoalTasks returns the open tasks with an active, unreleased agent on machine.
func (b *Book) GoalTasks(machine string, canonical func(string) string) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []Todo
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		for _, a := range t.Agents {
			if canonical(a.MachineID) == machine && a.ReleasedAt == nil && a.DismissedAt == nil {
				out = append(out, CopyTodo(t))
				break
			}
		}
	}
	return out
}

// ConversationTasks projects every row for the conversation host.
func (b *Book) ConversationTasks() []taskapp.ConversationTask {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]taskapp.ConversationTask, 0, len(b.rows))
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		links := make([]db.TodoAgentRow, 0, len(t.Agents))
		for _, a := range t.Agents {
			links = append(links, db.TodoAgentRow{MachineID: a.MachineID, SessionID: a.SessionID, Via: a.Via, DismissedAt: a.DismissedAt})
		}
		out = append(out, taskapp.RestoreConversationTask(db.TodoRow{
			ID: t.ID, Title: t.Title, Notes: t.Notes, Origin: t.Origin,
		}, links, t.Supervision != nil, t.DoneAt != nil || t.CancelledAt != nil))
	}
	return out
}

// AvailableOpenCount returns the open, non-cancelled count, or -1 before the inventory is loaded.
func (b *Book) AvailableOpenCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.loaded {
		return -1
	}
	n := 0
	for _, t := range b.rows {
		if t != nil && t.DoneAt == nil && !t.Cancelled() {
			n++
		}
	}
	return n
}

// WakeTasks returns direction rows considered by the wake-state check.
func (b *Book) WakeTasks(leader string, leaders []string) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !MatchesSupervisorDirection(*t, leader, leader, leaders) {
			continue
		}
		out = append(out, CopyTodo(t))
	}
	return out
}

// OverlapCandidates returns non-ask rows that are not cancelled or failed starts and are still recent after closing.
func (b *Book) OverlapCandidates() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	const dispatchRecentClose = 15 * time.Minute
	out := make([]Todo, 0, len(b.rows))
	for _, t := range b.rows {
		if t == nil || isAskTodo(t.ID) || t.Cancelled() || t.FailedStart() {
			continue
		}
		if t.DoneAt != nil && time.Since(*t.DoneAt) > dispatchRecentClose {
			continue
		}
		out = append(out, CopyTodo(t))
	}
	return out
}

// PoolTasks returns open IDs and the open rows that may carry a plan pool.
func (b *Book) PoolTasks() (map[string]bool, []Todo) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	ids := make(map[string]bool, len(b.rows))
	var tasks []Todo
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() {
			continue
		}
		ids[t.ID] = true
		if t.PlanID != "" {
			tasks = append(tasks, CopyTodo(t))
		}
	}
	return ids, tasks
}

// DirectionActiveRows collects the active agent entries for one direction.
func (b *Book) DirectionActiveRows(dirID string, leaders []string) autopull.DirectionEntries {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var entries autopull.DirectionEntries
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !MatchesSupervisorDirection(*t, dirID, dirID, leaders) {
			continue
		}
		if !t.PlanPending && DirectionIdle(t) {
			continue
		}
		agents := make([]autopull.LinkedAgent, 0)
		for _, a := range t.Agents {
			if a.Active() {
				agents = append(agents, autopull.Link(a.MachineID, a.SessionID))
			}
		}
		entries.Add(t.ID, t.PlanPending, agents)
	}
	return entries
}

// Generation returns the current row generation.
func (b *Book) Generation() uint64 { return b.gen.Load() }

type stageAgentUnlinker interface {
	UnlinkTodoAgent(ctx context.Context, todoID, machineID, sessionID string) error
}

// ReleaseStageAgent unlinks the expected stage agent when it is still current and removes its active-session index.
func (b *Book) ReleaseStageAgent(ctx context.Context, todoID string, expected TodoAgent, store stageAgentUnlinker) (bool, error) {
	machine, session := expected.MachineID, expected.SessionID
	if machine == "" || session == "" {
		return false, nil
	}
	b.writing.Lock()
	_ = b.Ensure(ctx, todoID)
	var linked bool
	b.mu.RLock()
	if target := b.rows[todoID]; target != nil {
		for _, a := range target.Agents {
			if a.MachineID == machine && a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil {
				linked = rolepipeline.SameLinkTime(a.LinkedAt, expected.LinkedAt) && a.Source == expected.Source
				break
			}
		}
	}
	b.mu.RUnlock()
	if !linked {
		b.writing.Unlock()
		return false, nil
	}
	if store != nil {
		if err := store.UnlinkTodoAgent(ctx, todoID, machine, session); err != nil {
			b.writing.Unlock()
			return false, fmt.Errorf("unlink finished stage agent: %w", err)
		}
	}
	now := time.Now().UTC()
	b.mu.Lock()
	if target := b.rows[todoID]; target != nil {
		for i := range target.Agents {
			a := &target.Agents[i]
			if a.MachineID == machine && a.SessionID == session {
				a.ReleasedAt, a.DismissedAt = &now, &now
				break
			}
		}
		target.UpdatedAt = now
	}
	key := [2]string{machine, session}
	if b.activeBySession[key] == todoID {
		delete(b.activeBySession, key)
	}
	b.unlockMutated(todoID)
	b.writing.Unlock()
	return true, nil
}

// SetStageKind stores a stage judge's kind when the row still exists.
func (b *Book) SetStageKind(todoID, kind string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t := b.rows[todoID]; t != nil {
		t.StageKind = kind
	}
}

// TerminalOwned reports whether the row was completed by review at acceptedAt and still has exactly one live target worker.
func (b *Book) TerminalOwned(id string, acceptedAt time.Time, machine, session string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.rows[id]
	if t == nil || t.DoneAt == nil || !t.DoneAt.Equal(acceptedAt) || t.DoneBy != db.DoneByReview ||
		b.activeBySession[[2]string{machine, session}] != "" {
		return false
	}
	linked := 0
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if a.MachineID != machine || a.SessionID != session {
			return false
		}
		linked++
	}
	return linked == 1
}

// TurnPruneFacts returns closed/missing IDs and active agent references for the turn ledger.
func (b *Book) TurnPruneFacts(ids []string, hasRowCache bool) (gone []string, activeRefs map[[2]string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.loaded {
		return nil, nil
	}
	for _, id := range ids {
		t := b.rows[id]
		if t == nil || t.DoneAt != nil {
			gone = append(gone, id)
		}
	}
	if hasRowCache {
		activeRefs = map[[2]string]bool{}
		for _, t := range b.rows {
			if t == nil || t.DoneAt != nil {
				continue
			}
			for _, a := range t.Agents {
				if a.Active() {
					activeRefs[[2]string{a.MachineID, a.SessionID}] = true
				}
			}
		}
	}
	return gone, activeRefs
}

// OpenTaskOf returns the active-index owner's open state, update time and user-check protection.
func (b *Book) OpenTaskOf(key [2]string) (open bool, touched time.Time, userCheck bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	id, ok := b.activeBySession[key]
	if !ok {
		return false, time.Time{}, false
	}
	t := b.rows[id]
	if t == nil {
		return true, time.Time{}, false
	}
	return true, t.UpdatedAt, t.Supervision.StateOf(*t) == ReviewUserCheck
}

// SnapshotOpen returns asked-filtered open rows, failed-start rows and every row when failed starts need triage.
func (b *Book) SnapshotOpen(asked map[string]bool) (open, failed, all []Todo) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		switch {
		case asked[t.ID]:
		case t.DoneAt == nil:
			open = append(open, CopyTodo(t))
		case t.FailedStart():
			failed = append(failed, CopyTodo(t))
		}
	}
	if len(failed) > 0 {
		all = make([]Todo, 0, len(b.rows))
		for _, t := range b.rows {
			if t != nil {
				all = append(all, CopyTodo(t))
			}
		}
	}
	return open, failed, all
}

func snapshotPartOfBook(t Todo) string {
	return livesnapshot.PartOfParent(t.ID, t.PartOf, isAskTodo(t.ID), strings.HasPrefix(t.ID, "todo_od_"))
}

func parentCloseoutChildOutcomeBook(t Todo) (string, string) {
	cancelNote := ""
	if t.Supervision != nil {
		for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
			r := t.Supervision.Reviews[i]
			if r.Verdict == ReviewCancelled && strings.TrimSpace(r.Note) != "" {
				cancelNote = r.Note
				break
			}
		}
	}
	startErr := t.StartError
	if t.FollowUpStartFailed() {
		startErr = ""
	}
	return taskapp.ParentCloseoutChildOutcome(t.Cancelled(), t.CancelledReason, t.DoneReason, cancelNote, startErr,
		prompts.ParentCloseoutOutcomeCancelled, prompts.ParentCloseoutOutcomeStartFailed, prompts.ParentCloseoutOutcomeDone)
}

// SnapshotTasks returns the visible open/recent rows and the child rollups computed in the same read.
func (b *Book) SnapshotTasks(asked map[string]bool, includeRecent bool) ([]Todo, map[string]taskapp.SnapshotChildren) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	children := map[string]taskapp.SnapshotChildren{}
	list := make([]Todo, 0)
	for _, row := range b.rows {
		if row == nil {
			continue
		}
		if parentID := snapshotPartOfBook(*row); parentID != "" {
			outcome := ""
			if row.DoneAt != nil || row.Cancelled() || row.StartError != "" {
				outcome, _ = parentCloseoutChildOutcomeBook(*row)
			}
			children[parentID] = children[parentID].Count(outcome)
		}
		if asked[row.ID] {
			continue
		}
		if row.DoneAt == nil || (includeRecent && row.Origin != "" && time.Since(*row.DoneAt) < 24*time.Hour && time.Since(row.UpdatedAt) < 7*24*time.Hour) {
			list = append(list, CopyTodo(row))
		}
	}
	return list, children
}

// OtherNamedOwner reports whether one of the session aliases is active on another to-do.
func (b *Book) OtherNamedOwner(machine, todoID string, sessionIDs map[string]bool) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for id := range sessionIDs {
		if owner := b.activeBySession[[2]string{machine, id}]; owner != "" && owner != todoID {
			return true
		}
	}
	return false
}

func PendingAgentWaitReview(t Todo, now time.Time) *TaskReview {
	if t.Supervision == nil {
		return nil
	}
	for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
		r := &t.Supervision.Reviews[i]
		w := r.AgentWait
		if w == nil {
			continue
		}
		if w.WakeSentAt.IsZero() && (w.Outcome != "" || i == len(t.Supervision.Reviews)-1 || !r.Until.IsZero() && !now.Before(r.Until)) {
			return r
		}
	}
	return nil
}

// PendingAgentWaits returns open rows with an unsent wait review due for the sweep.
func (b *Book) PendingAgentWaits(now time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range b.rows {
		if t != nil && t.DoneAt == nil && PendingAgentWaitReview(*t, now) != nil {
			out = append(out, CopyTodo(t))
		}
	}
	return out
}

// HasOpenChild reports whether any real child of id is still open.
func (b *Book) HasOpenChild(id string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for childID := range b.childrenByTodo[id] {
		if child := b.rows[childID]; child != nil && child.DoneAt == nil {
			return true
		}
	}
	return false
}

// UserCheckIDs returns rows currently needing or asking for user verification.
func (b *Book) UserCheckIDs() map[string]bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	ids := map[string]bool{}
	for id, t := range b.rows {
		if t == nil {
			continue
		}
		if (t.DoneAt == nil && t.Supervision.StateOf(*t) == ReviewUserCheck) || UserCheckAsked(*t) {
			ids[id] = true
		}
	}
	return ids
}

type criterionProofBook struct{ proofAt *time.Time }

func criterionProofsForPRBook(t Todo, rawURL string) []criterionProofBook {
	key := triageNormalizePRURL(rawURL)
	var out []criterionProofBook
	add := func(artifacts []assistantwire.CriterionArtifact, proofAt *time.Time) {
		for _, a := range artifacts {
			if a.Kind == assistantwire.CriterionArtifactKindPr && triageNormalizePRURL(a.URL) == key {
				out = append(out, criterionProofBook{proofAt: proofAt})
				return
			}
		}
	}
	if t.Supervision == nil {
		return nil
	}
	for i := range t.Supervision.Criteria {
		c := &t.Supervision.Criteria[i]
		proofAt := c.EvidenceAt
		if proofAt == nil {
			proofAt = c.At
		}
		add(c.Artifacts, proofAt)
	}
	if len(t.Supervision.Criteria) == 0 && len(t.Supervision.Reviews) > 0 {
		r := &t.Supervision.Reviews[len(t.Supervision.Reviews)-1]
		for _, check := range r.Checks {
			add(check.Artifacts, &r.At)
		}
	}
	return out
}

func criterionEventAfterProofBook(t Todo, rawURL string, at time.Time) bool {
	for _, proof := range criterionProofsForPRBook(t, rawURL) {
		if proof.proofAt == nil || !at.Before(*proof.proofAt) {
			return true
		}
	}
	return false
}

// CriterionPRTasks returns open supervised tasks whose current proof accepts a new PR observation.
func (b *Book) CriterionPRTasks(rawURL string, at time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || t.Supervision == nil ||
			len(criterionProofsForPRBook(*t, rawURL)) == 0 || !criterionEventAfterProofBook(*t, rawURL, at) {
			continue
		}
		out = append(out, CopyTodo(t))
	}
	return out
}

func SameCriterionIdentity(a, b assistantwire.CriterionArtifact) bool {
	return a.Kind == b.Kind && triageNormalizePRURL(a.URL) == triageNormalizePRURL(b.URL) &&
		(a.Kind != assistantwire.CriterionArtifactKindDeploy || a.HeadOid == b.HeadOid)
}

// RecordCriterionObservation stores an observation on the live row when it is newer or absent.
func (b *Book) RecordCriterionObservation(id string, observation assistantwire.CriterionArtifact) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.rows[id]
	if task == nil {
		return
	}
	current := slices.Clone(task.CriterionObservations)
	found := false
	for i, old := range current {
		if SameCriterionIdentity(old, observation) {
			found = true
			prior, _ := time.Parse(time.RFC3339Nano, old.ObservedAt)
			at, _ := time.Parse(time.RFC3339Nano, observation.ObservedAt)
			if !at.Before(prior) {
				current[i] = observation
			}
			break
		}
	}
	if !found {
		current = append(current, observation)
	}
	task.CriterionObservations = current
}

// TouchCriterionObservation updates the read timestamp of an unchanged observation when due.
func (b *Book) TouchCriterionObservation(id string, observation assistantwire.CriterionArtifact) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.rows[id]
	if task == nil {
		return false
	}
	for i, old := range task.CriterionObservations {
		if SameCriterionIdentity(old, observation) {
			if old.ObservedAt == observation.ObservedAt || (observation.Kind == assistantwire.CriterionArtifactKindDeploy &&
				!todolist.ObservationRefreshDue(old.ObservedAt, observation.ObservedAt, deployRecheckBook)) {
				return false
			}
			task.CriterionObservations[i].ObservedAt = observation.ObservedAt
			return true
		}
	}
	return false
}

const deployRecheckBook = 10 * time.Minute

// ParkedDeployments returns open rows parked on a deployment observable by the current hub or external verifier.
func (b *Book) ParkedDeployments(hub string, externalAvailable bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range b.rows {
		if t == nil {
			continue
		}
		d, ok := ParkedDeployment(TodoParking(*t))
		if !ok || t.DoneAt != nil || t.Cancelled() {
			continue
		}
		if (d.Local() && hub != "") || (!d.Local() && externalAvailable) {
			out = append(out, CopyTodo(t))
		}
	}
	return out
}

func ParkIssueURL(r *TaskReview) string {
	if r == nil || r.Handoff != nil || r.Evidence == nil || r.Evidence.IsScheduledRecheck() ||
		(r.WaitingOn != ParkExternalEvent && r.WaitingOn != ParkSomeoneElse) {
		return ""
	}
	return GithubIssueURL(r.Evidence.URL)
}

// ParkedIssues returns non-ask open rows parked on a GitHub issue.
func (b *Book) ParkedIssues() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Todo, 0)
	for _, t := range b.rows {
		if t == nil || t.DoneAt != nil || isAskTodo(t.ID) {
			continue
		}
		if ParkIssueURL(t.Supervision.Parking()) != "" {
			out = append(out, CopyTodo(t))
		}
	}
	return out
}
