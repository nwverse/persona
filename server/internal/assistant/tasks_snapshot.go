package assistant

import (
	"cmp"
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- what the assistant sees ----

// snapshotOpenTodos reads the index and its full count. The cached snapshot keeps every candidate for
// livesnapshot.Scope to select afterward. A failed start is open as long as the app counts it open.
func (s *Service) snapshotOpenTodos(ctx context.Context, web string) ([]prompts.SnapshotOpenTodo, int) {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil, 0
	}
	asked := s.askedInSnapshot(ctx)
	list, failed, allTodos := s.book().SnapshotOpen(asked)
	var all []readmodel.ListedTodo
	if len(allTodos) > 0 {
		all = make([]readmodel.ListedTodo, 0, len(allTodos))
		for _, t := range allTodos {
			all = append(all, readmodel.ListedTodo{Todo: t})
		}
	}
	cfg := s.settings(ctx)
	if len(failed) > 0 {
		s.todoReads().ActiveBlockers(ctx, all, s.todoReadAudience(ctx))
	}
	open := snapshotFailedStartsWithConfig(failed, all, time.Now(), s.location(ctx), cfg)
	for _, t := range failed {
		if open[t.ID] {
			list = append(list, t)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID < list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	out := make([]prompts.SnapshotOpenTodo, 0, len(list))
	for _, t := range list {
		out = append(out, livesnapshot.SnapshotOpenTodoRow(t.ID, t.Title, todoLink(web, t.ID), todoOwner(t), t.FailedStart() && !t.HasPriorAgentRound()))
	}
	return out, len(out)
}

// snapshotFailedStartsWithConfig uses the same projection as the app to count failed starts that still need attention.
func snapshotFailedStartsWithConfig(failed []todobook.Todo, all []readmodel.ListedTodo, now time.Time, loc *time.Location, cfg Settings) map[string]bool {
	if len(failed) == 0 {
		return nil
	}
	facts, prefs := make([]projection.Facts, len(all)), todoRevisionPrefsOf(cfg)
	for i := range all {
		facts[i] = readmodel.Facts(all[i], nil, loc)
		prefs.Apply(&facts[i])
	}
	views := projection.Views(facts, now)
	viewByID := make(map[string]assistantwire.TodoSummary, len(all))
	for i := range all {
		viewByID[all[i].ID] = views[i]
	}
	open := make(map[string]bool, len(failed))
	for _, t := range failed {
		v, ok := viewByID[t.ID]
		if !ok {
			f := readmodel.Facts(readmodel.ListedTodo{Todo: t}, nil, loc)
			prefs.Apply(&f)
			v = projection.View(f, now)
		}
		if workspace.ViewCountsAsOpen(v) {
			open[t.ID] = true
		}
	}
	return open
}

// askedInSnapshot excludes every eligible open ask from the ordinary rosters, not only the bounded
// snapshot lines; a pruned ask record is listed as an ordinary to-do but closing it needs confirmation.
func (s *Service) askedInSnapshot(ctx context.Context) map[string]bool {
	lines, _ := s.snapshotAskedLines(ctx, 0, false)
	return livesnapshot.AskedIDs(lines)
}

// snapshotTasks are the open todos plus recent conversation tasks that have ended, the highest-priority first: all of
// them (livesnapshot.Scope selects the rows for each conversation).
func (s *Service) snapshotTasks(ctx context.Context, web string) []prompts.SnapshotTask {
	return s.snapshotTasksIncludingRecent(ctx, web, true)
}

func (s *Service) snapshotTasksIncludingRecent(ctx context.Context, web string, includeRecent bool) []prompts.SnapshotTask {
	var list []todobook.Todo
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	asked := s.askedInSnapshot(ctx)
	list, children := s.book().SnapshotTasks(asked, includeRecent)
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID < list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	var all []livesnapshot.RankedTask
	now := time.Now()
	cfg := s.settings(ctx)
	loc := cfg.Zone.Location()
	asks := s.todoAsksInZone(ctx, loc, nil)
	var blockersByTodo map[string][]assistantwire.TodoActiveBlocker
	hasPrerequisites := make(map[string]bool)
	if len(list) > 0 {
		tmp := make([]readmodel.ListedTodo, len(list))
		for i := range list {
			tmp[i] = readmodel.ListedTodo{Todo: list[i]}
		}
		s.todoReads().ActiveBlockers(ctx, tmp, s.todoReadAudience(ctx))
		blockersByTodo = make(map[string][]assistantwire.TodoActiveBlocker)
		for i := range tmp {
			if len(tmp[i].Prerequisites) > 0 {
				hasPrerequisites[tmp[i].ID] = true
			}
			if len(tmp[i].ActiveBlockers) > 0 {
				blockersByTodo[tmp[i].ID] = tmp[i].ActiveBlockers
			}
		}
	}
	var openIDs []string
	for _, t := range list {
		if t.DoneAt == nil {
			openIDs = append(openIDs, t.ID)
		}
	}
	reposByTodo := s.loadOpenTodoRepositories(ctx, openIDs)
	queued, err := s.queuedTodoTasks(ctx)
	if err != nil {
		s.logf("snapshot: read placement waits: %v", err)
	}
	type snapshotRow struct {
		todo   todobook.Todo
		agents []proto.Session
		st     string
	}
	rows := make([]snapshotRow, 0, len(list))
	lists := machineSessions{} // each machine listed once for all the tasks
	for _, t := range list {
		// The hold as the apps read it (currentDelivery): a parked wait or a supervisor's unreviewed hold is not the owner's.
		t.Delivery = currentDelivery(t)
		agents := s.taskAgentsIn(ctx, t, lists)
		st := t.TaskState(agents)
		if t.DoneAt == nil {
			if st == "not_started" && len(agents) == 0 && s.taskStartInFlight(t.ID) {
				st = "starting"
			}
			review := ""
			if t.Supervision != nil {
				review = t.Supervision.StateOf(t)
			}
			var ask *readmodel.TodoAsk
			if a, ok := asks[t.ID]; ok {
				ask = triageOpenAsk(&a)
			}
			decisionRow := []readmodel.ListedTodo{{Todo: t}}
			if err := s.listDecisionReviews(ctx, decisionRow); err != nil {
				decisionRow[0].DecisionReview = nil // a missing dismissal record fails closed: the owner wait stays
			}
			decision := decisionRow[0].DecisionReview
			dismissed := decision != nil && decision.DismissalID != ""
			atRest := st == "followup" || st == "unread" || st == "not_started"
			switch {
			case t.Delivery.WaitsForOwner() || !dismissed && (review == todobook.ReviewNeedsUser || ask != nil && (ask.Outcome == acceptance.OutcomeDecide || ask.Outcome == acceptance.OutcomeCannot)):
				st = "owner_wait"
			case atRest && (st == "unread" || review == todobook.ReviewPending || deliveryAwaitsReview(t, agents) ||
				ask != nil && (ask.Outcome == "" || ask.Outcome == acceptance.OutcomeDone)):
				st = "awaiting_review"
			}
			// The hub snapshot follows the same owner / Accepted / Seen decision table as every client. In particular,
			// dismissing a review keeps an independent delivery approval, reopening accepted work does not erase acceptance,
			// and Seen files only an ordinary finished turn (#5707, #5732).
			rule, canWait := snapshotDoneRuleWithConfig(t, agents, ask, decision, blockersByTodo[t.ID], now, loc, cfg)
			switch {
			case canWait:
				st = taskStateCanWait
			case rule == ruleOwnerDecides:
				st = "owner_wait"
			case rule == ruleAccepted:
				st = "done"
			case rule == ruleSeen:
				st = taskStateSeenOpen // the owner has seen it, nobody closed it: open, theirs to tick (#19378)
			}
			if st == "not_started" || st == "followup" {
				var gate *assistantwire.RepoGate
				if bound := reposByTodo[t.ID]; len(bound) > 0 {
					gate = readmodel.RepoGate(t, bound)
				}
				if prState := openPRSnapshotState(triageOpenPRs(t, now), gate); prState != "" {
					st = prState
				}
			}
			if st == "not_started" {
				switch {
				case review == todobook.ReviewParked:
					st = "parked"
				case undispatchedExternalWait(t):
					st = "waiting"
				case reconnectStartPending(t, queued[t.ID]):
					st = "waiting"
				case t.Kind == db.KindConcern:
					st = "tracking"
				}
			}
		}
		rows = append(rows, snapshotRow{todo: t, agents: agents, st: st})
	}
	// Keep the running/waiting rollup alongside the completion count.
	for _, row := range rows {
		if parentID := snapshotPartOf(row.todo); row.todo.DoneAt == nil && parentID != "" {
			children[parentID] = children[parentID].RollState(row.st)
		}
	}
	type origin struct{ id, title, link string }
	origins := map[string]origin{} // each conversation looked up once for all the tasks it handed out
	for _, row := range rows {
		t, agents, st := row.todo, row.agents, row.st
		if t.DoneAt == nil {
			st = children[t.ID].ParentState(st)
		}
		if t.DoneAt != nil && st == "followup" && time.Since(t.UpdatedAt) > 24*time.Hour {
			continue
		}
		if st == "done" && t.DoneBy == db.DoneByAuto {
			st = "auto_done"
		}
		task := snapshotTask(t, st, agents, now)
		if t.DoneAt == nil {
			if task.Session == "" && !todobook.TodoHasActiveAgent(t) {
				children[t.ID].SetSnapshotProgress(&task)
				if hasPrerequisites[t.ID] {
					plan, err := s.readinessPlan(ctx, t)
					if err == nil {
						readiness, err := s.readTodoReadiness(ctx, t, plan, false)
						if err == nil && len(readiness.prerequisiteIDs) > 0 {
							task.After = taskapp.SnapshotAfter(s.todoAfterOutcomes(readiness), readiness.ready())
						}
					}
				}
			}
			if pending := queued[t.ID]; reconnectStartPending(t, pending) {
				task.PlacementWait = pending.Queue.Reason
			} else {
				task.PlacementWait = s.placementWaitReason(ctx, pending)
			}
			if task.PlacementWait != "" && (st == "not_started" || st == "followup") {
				task.State = task.PlacementWait
				task.Unstarted = false
				task.PlacementWait = "" // the wait is already the task's status line
			}
		}
		if st == "failed" && task.Last == "" {
			task.Last = clip(oneLine(t.StartError), 80) // why it did not start, for the morning brief (#4124)
		}
		task.Link = todoLink(web, t.ID)
		from, known := origins[t.Origin]
		if !known {
			from.id, from.title, from.link = s.originAttribution(ctx, t, web)
			origins[t.Origin] = from
		}
		task.OriginID, task.OriginTitle, task.OriginLink = from.id, from.title, from.link
		if t.Supervision != nil && t.Supervision.Supervisor != "" && t.Supervision.Supervisor != cfg.Main {
			task.SupervisedElsewhere = true
		}
		if t.Cancelled() {
			task.CancelledReason = clip(oneLine(cmp.Or(t.CancelledReason, t.DoneReason)), 80)
			if !projection.DirectCancelOverride(t.DoneBy, t.DoneReason) && t.Supervision != nil {
				for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
					if r := t.Supervision.Reviews[i]; r.Verdict == todobook.ReviewCancelled && r.Note != "" && projection.ReviewCancelApplies(r.At, t.ReopenedAt) {
						task.CancelledReason = clip(oneLine(r.Note), 80)
						break
					}
				}
			}
		}
		for _, step := range s.taskLineage(t.ID) {
			if !step.Current {
				continue
			}
			task.Continues, task.ContinuesLink = step.Continues, todoLink(web, step.Continues)
			task.SupersededBy, task.SupersededByLink = step.SupersededBy, todoLink(web, step.SupersededBy)
		}
		task.Delivery = clip(oneLine(deliverySummary(t)), 80)
		var rank int
		task.Health, rank = taskHealth(t, agents, now) // supervised tasks: what needs the assistant first (supervise.go)
		if dismissed, err := s.dismissals.Dismissed(ctx, t.ID, currentDecisionReview(t)); err == nil && dismissed && !t.Delivery.WaitsForOwner() {
			// The owner chose Don't handle on this decision: not theirs to answer now, so it is not raised again. An
			// independent delivery approval is a different owner wait and keeps both its state and its priority (#5732).
			task.Health, rank = "你选了不处理这个决定", 6 // i18n-ignore: the snapshot's words, as taskHealth has them
		}
		if v := t.Supervision; v.StateOf(t) == todobook.ReviewParked {
			task.Health = parkedHealth(v.ParkedOf(), loc) // until when, in the owner's zone (parked.go)
		}
		if st == taskStateCanWait {
			task.Health, rank = "", 6 // the state already describes the deferred wait
		}
		if undispatchedExternalWait(t) {
			task.Unstarted = false
			if p := t.Supervision.Parking(); p != nil {
				task.Health = clip(task.Health, 160)
				if !now.Before(p.Until) {
					rank = 0
				}
			} else {
				task.Last = clip(oneLine(t.WaitingOn), 80)
				if _, ready := s.todoAfterReadyState(ctx, t); ready {
					rank = 0
				}
			}
		}
		if o, ok := s.orphans.Snapshot(t.ID); ok && t.DoneAt == nil {
			task.Orphan = o.Reason() // nobody works on it any more (tasks_orphan.go)
			if task.Health == "正常" { // i18n-ignore: the snapshot's words, as taskHealth has them
				task.Health, rank = "没人在做", 2 // i18n-ignore: the snapshot's words
			}
		}
		if t.Supervision != nil {
			task.DoneWhen = len(t.Supervision.DoneWhen)
			if p := t.Supervision.Progress; p != nil && !todobook.IsCodexRouteProgress(p) {
				lead := taskLead(st, agents)
				if livesnapshot.ShowProgressReport(st, t.Supervision.StateOf(t), todobook.ReviewUserCheck, taskStateSeenOpen, p.Kind, supervisequeue.UpReportProgress, task.Last, p.At, lead.UpdatedAt, t.DoneAt) {
					reported(&task, p, lead, loc)
				}
			}
		}
		var due time.Time
		var highPriority bool
		if task.Unstarted {
			if d, ok := t.DueBy(loc); ok && !d.After(now.Add(24*time.Hour)) {
				due = d
			}
			highPriority = t.Priority == db.PriorityHigh
		}
		all = append(all, livesnapshot.NewRankedTask(task, rank, t.DoneAt == nil, due, highPriority))
	}
	return livesnapshot.SortTasks(all)
}

func snapshotPartOf(t todobook.Todo) string {
	return livesnapshot.PartOfParent(t.ID, t.PartOf, isAskTodo(t.ID), isOutsideDecisionTodo(t.ID))
}

func todoOwner(t todobook.Todo) prompts.SnapshotOwner {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return livesnapshot.TodoOwner(t.Origin, t.ConversationID, sup, undispatchedExternalWait(t))
}

func (s *Service) taskStartInFlight(id string) bool {
	if id == "" {
		return false
	}
	return s.tasks.starts.InFlight(id) || s.rolePipelines.StartingFor(id)
}

func snapshotTask(t todobook.Todo, st string, agents []proto.Session, now time.Time) prompts.SnapshotTask {
	task := prompts.SnapshotTask{ID: t.ID, Title: clip(oneLine(t.Title), 60), State: taskStateLabel(st), Owner: todoOwner(t), Unstarted: st == "not_started"}
	if st == "done" || st == "auto_done" || st == "cancelled" {
		task.ClosedAt = t.DoneAt
	}
	last := taskLead(st, agents)
	if st == "interrupted" && last.TurnErrorKind == proto.TurnErrorStopped {
		task.State = taskStateLabel("stopped")
	}
	taskapp.SetSnapshotAgent(&task, last, now)
	return task
}

func reported(task *prompts.SnapshotTask, p *todobook.TaskProgress, lead proto.Session, loc *time.Location) {
	livesnapshot.ApplyReported(task, p.Kind, p.Step, p.Steps, p.Text, p.At, lead, loc)
}

// snapshotDoneRule reuses the clients' triage decision table for owner decisions and the two open-at-rest Done
// transitions the snapshot needs: accepted and ordinarily Seen. Working, concern, open-PR and acceptance-required rows
// keep their existing snapshot projection instead of getting a second, divergent copy of those rules here.
func snapshotDoneRule(t todobook.Todo, agents []proto.Session, ask *readmodel.TodoAsk, decision *projection.DecisionReview, now time.Time, loc *time.Location) string {
	rule, _ := snapshotDoneRuleWithConfig(t, agents, ask, decision, nil, now, loc, Settings{})
	return rule
}

func snapshotDoneRuleWithConfig(t todobook.Todo, agents []proto.Session, ask *readmodel.TodoAsk, decision *projection.DecisionReview, activeBlockers []assistantwire.TodoActiveBlocker, now time.Time, loc *time.Location, cfg Settings) (rule string, canWait bool) {
	lookup := func(machine, session string) (proto.Session, bool) {
		for _, c := range agents {
			if c.MachineID == machine && c.SessionID == session {
				return c, true
			}
		}
		return proto.Session{}, false
	}
	lt := readmodel.ListedTodo{Todo: t, Ask: ask, DecisionReview: decision, ActiveBlockers: activeBlockers}
	sessions := make(map[[2]string]proto.Session, len(agents))
	for _, c := range agents {
		sessions[[2]string{c.MachineID, c.SessionID}] = c
	}
	f := readmodel.Facts(lt, sessions, loc)
	todoRevisionPrefsOf(cfg).Apply(&f)
	view := projection.View(f, now)
	return todoTriageFromProjectionView(lt, view, lookup).Rule, view.CanWait
}

func deliveryAwaitsReview(t todobook.Todo, agents []proto.Session) bool {
	return livesnapshot.DeliveryAwaitsReview(t.DoneAt != nil, t.Kind == db.KindConcern, t.Delivery != nil && t.Delivery.State == stages.DeliveryLive, t.TaskState(agents))
}

// taskStateCanWait is the snapshot state of a deferred owner wait: the list section's own name.
const taskStateCanWait = string(assistantwire.TodoListSectionCanWait)

// taskStateSeenOpen is an ordinary finished turn the owner has seen on a task nobody closed (rule 9a, the To-dos page's
// Check and close, #19378): open work, not done.
const taskStateSeenOpen = "seen_open"

var (
	snapshotPlan   = livesnapshot.Plan
	taskLead       = livesnapshot.Lead
	taskStateLabel = livesnapshot.TaskStateLabel
)
