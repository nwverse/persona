package schedule

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ScheduledRunDispatch is the durable dispatch/watch identity for an initial scheduled run or an automatic retry.
// Initial runs write it to assistant.delayed_waits before runDue persists assistant.tasks, preserving at-most-once
// semantics across restarts:
//   - unclaimed (Claim == ""): definitely not dispatched yet; recovery either dispatches it or records a visible skip.
//   - claimed without RunID (Claim != "", RunID == ""): delivery is uncertain unless assistant.runs already holds the
//     occurrence; otherwise recovery marks the run failed with delivery_unknown and never sends again.
//   - watching (RunID != ""): already delivered and recorded; recovery rebuilds watchScheduledRun for the remaining
//     watch budget without resending.
//
// A delayed retry keeps scheduledLimitRetry as its pre-dispatch authority and attaches this record under its claim
// immediately before runTask; RunID then has the same watching meaning as it does for an initial run.
type ScheduledRunDispatch struct {
	TaskID    string    `json:"task_id"`
	Kind      string    `json:"kind"`
	Repeat    string    `json:"repeat"`
	Title     string    `json:"title,omitempty"`
	Due       time.Time `json:"due"`
	StartedAt time.Time `json:"started_at"`
	MachineID string    `json:"machine_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Space     string    `json:"space,omitempty"`
	Facts     bool      `json:"facts,omitempty"`
	Report    bool      `json:"report,omitempty"`
	PageID    string    `json:"page_id,omitempty"`

	RunID           string    `json:"run_id,omitempty"`
	RunAt           time.Time `json:"run_at,omitzero"`
	RunOf           time.Time `json:"run_of,omitzero"`
	RunMachineID    string    `json:"run_machine_id,omitempty"`
	RunMachineName  string    `json:"run_machine_name,omitempty"`
	RunSessionID    string    `json:"run_session_id,omitempty"`
	RunConversation string    `json:"run_conversation,omitempty"`
	PromptRunID     string    `json:"prompt_run_id,omitempty"`
	QuietOK         bool      `json:"quiet_ok,omitempty"`
	StateRunKey     string    `json:"state_run_key,omitempty"`
	StateRevision   uint64    `json:"state_revision,omitempty"`
}

func (d *ScheduledRunDispatch) SetWatching(run ScheduleRun, machineName, promptRunID string, quietOK bool, stateRunKey string, stateRevision uint64) {
	d.RunID = run.ID
	d.RunAt = run.At.UTC()
	d.RunOf = run.Of.UTC()
	d.RunMachineID = run.MachineID
	d.RunMachineName = machineName
	d.RunSessionID = run.SessionID
	d.RunConversation = run.Conversation
	d.PromptRunID = promptRunID
	d.QuietOK = quietOK
	d.StateRunKey = stateRunKey
	d.StateRevision = stateRevision
}

// ScheduledRunWatch carries in-memory tracking options for an active or rebuilt watchScheduledRun goroutine.
type ScheduledRunWatch struct {
	waitID   string
	token    string
	rebuilt  bool
	Timeout  time.Duration `json:"-"`
	baseline scheduledrun.Baseline
}

// scheduledDispatchTracker links an in-flight runTaskTracked call to its claimed delayed_waits entry.
type scheduledDispatchTracker struct {
	waitID   string
	token    string
	watching bool
	baseline scheduledrun.Baseline
}

// scheduledDispatchPlan is the outcome of validating an unclaimed pending dispatch against live schedule state.
// Zero value drops the wait without dispatching or recording a skip.
type scheduledDispatchPlan struct {
	run        bool
	skip       bool
	skipReason string
	skipEnded  bool
	task       Task
}

func NewScheduledDispatchWait(t Task, due, startedAt, readyAt time.Time) DelayedWait {
	return DelayedWait{
		ID:   scheduledrun.DispatchWaitID(t.ID, due, startedAt),
		Kind: DelayedScheduledDispatch,
		At:   readyAt.UTC(),
		Dispatch: &ScheduledRunDispatch{
			TaskID:    t.ID,
			Kind:      t.Kind(),
			Repeat:    t.Repeat,
			Title:     t.Label(),
			Due:       due.UTC(),
			StartedAt: startedAt.UTC(),
			MachineID: t.MachineID,
			SessionID: t.SessionID,
			Space:     t.Space,
			Facts:     t.Facts,
			Report:    t.Report,
			PageID:    t.PageID,
		},
	}
}

func (c *Component) scheduleNow() time.Time {
	if c.sched.now != nil {
		return c.sched.now()
	}
	return time.Now()
}

func findScheduledOccurrenceRun(runs []ScheduleRun, d *ScheduledRunDispatch) (ScheduleRun, bool) {
	if d == nil {
		return ScheduleRun{}, false
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if scheduledrun.InitialRunMatches(d.TaskID, d.Due, d.StartedAt, r.RefID, r.Due, r.At, r.Manual, r.Retried) {
			return r, true
		}
	}
	return ScheduleRun{}, false
}

// scheduledDispatchDecision determines whether an unclaimed pending dispatch should run, record a visible skip, or be
// dropped. Uncommitted entries (where assistant.tasks never saved StartedAt) are always dropped so runDue handles them.
func (c *Component) scheduledDispatchDecision(ctx context.Context, w DelayedWait, now time.Time) (scheduledDispatchPlan, error) {
	d := w.Dispatch
	if d == nil {
		return scheduledDispatchPlan{}, nil
	}
	loc := c.host.Location(ctx)
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return scheduledDispatchPlan{}, err
	}
	var cur Task
	i := sc.IndexLocked(d.TaskID)
	found := i >= 0
	if found {
		cur = sc.Tasks[i]
	}
	_, recorded := findScheduledOccurrenceRun(sc.Runs, d)
	sc.Mu.Unlock()

	if !found || recorded {
		return scheduledDispatchPlan{}, nil
	}
	if !cur.LastRun.Equal(d.StartedAt) {
		// Before StartedAt: crash happened before assistant.tasks persisted started(now), so runDue still owns it.
		// After StartedAt: a newer run already started since this occurrence.
		return scheduledDispatchPlan{}, nil
	}
	if cur.Repeat == RepeatOnce {
		if cur.Enabled {
			// Every re-armed one-off belongs to runDue, including one already due during recovery.
			return scheduledDispatchPlan{}, nil
		}
		return scheduledDispatchPlan{run: true, task: cur}, nil
	}
	if !cur.Enabled {
		return scheduledDispatchPlan{}, nil
	}
	if !cur.Until.IsZero() && !now.Before(cur.Until) {
		return scheduledDispatchPlan{skip: true, skipReason: i18n.T(c.host.Lang(ctx), "assistant-schedule.until"), skipEnded: true, task: cur}, nil
	}
	switch cur.Repeat {
	case RepeatDaily, RepeatCron:
		if now.Sub(d.Due) >= dailyCatchUp {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(c.host.Lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
		if next := cur.Next(d.StartedAt, loc); !next.IsZero() && !next.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(c.host.Lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	case RepeatInterval:
		if !cur.At.IsZero() && !cur.At.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(c.host.Lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	}
	return scheduledDispatchPlan{run: true, task: cur}, nil
}

// restoreUnclaimedScheduledDispatch handles an unclaimed pending dispatch during startup recovery before scheduleLoop
// runs runDue. Drops and skips settle synchronously so scheduleLoop sees the final state immediately; dispatches run
// asynchronously because assistant.tasks already holds StartedAt and will not double-fire them.
func (c *Component) restoreUnclaimedScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	if w.Dispatch == nil {
		return true
	}
	now := c.scheduleNow()
	if w.At.After(now) {
		go c.runScheduledDispatch(ctx, w, Task{}, true)
		return true
	}
	plan, err := c.scheduledDispatchDecision(ctx, w, now)
	if err != nil {
		c.host.Logf("restore pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if plan.run {
		c.sched.startInflight()
		go func() {
			defer c.sched.endInflight()
			c.runScheduledDispatch(ctx, w, plan.task, true)
		}()
		return true
	}
	token := randomHex(16)
	claimed, ok, err := c.ClaimDelayedWait(ctx, w.ID, token, now)
	if err != nil {
		c.host.Logf("claim pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !ok {
		return true
	}
	plan, err = c.scheduledDispatchDecision(ctx, claimed, c.scheduleNow())
	if err != nil {
		_, _ = c.releaseDelayedWait(context.Background(), claimed.ID, token, DelayedWaitRetryAt())
		c.host.Logf("revalidate pending scheduled dispatch %s: %v", claimed.ID, err)
		return false
	}
	switch {
	case plan.run:
		c.sched.startInflight()
		go func() {
			defer c.sched.endInflight()
			c.dispatchClaimedScheduledRun(plan.task, claimed, token, true)
		}()
		return true
	case plan.skip:
		if err := c.recordScheduledDispatchSkip(ctx, plan.task, claimed, plan.skipReason, plan.skipEnded); err != nil {
			_, _ = c.releaseDelayedWait(context.Background(), claimed.ID, token, DelayedWaitRetryAt())
			c.host.Logf("record skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		if err := c.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			c.host.Logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	default:
		if err := c.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			c.host.Logf("drop pending scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	}
}

// runScheduledDispatch claims and dispatches one pending scheduled run, preserving at-most-once semantics.
func (c *Component) runScheduledDispatch(ctx context.Context, w DelayedWait, taskHint Task, restored bool) {
	if w.Dispatch == nil {
		return
	}
	if restored && !scheduledrun.WaitForDeadline(ctx, w.At) {
		return
	}
	if ctx.Err() != nil || c.host.IsStopping() {
		return
	}
	if !restored {
		token := randomHex(16)
		claimNow := c.scheduleNow().UTC()
		if w.At.After(claimNow) {
			claimNow = w.At
		}
		claimed, ok, err := c.ClaimDelayedWait(ctx, w.ID, token, claimNow)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.rearmScheduledDispatch(ctx, w, err)
			return
		}
		if !ok {
			return
		}
		c.dispatchClaimedScheduledRun(taskHint, claimed, token, false)
		return
	}

	if _, err := c.scheduledDispatchDecision(ctx, w, c.scheduleNow()); err != nil {
		c.rearmScheduledDispatch(ctx, w, err)
		return
	}
	token := randomHex(16)
	claimed, ok, err := c.ClaimDelayedWait(ctx, w.ID, token, c.scheduleNow())
	if err != nil {
		c.rearmScheduledDispatch(ctx, w, err)
		return
	}
	if !ok {
		return
	}
	plan, err := c.scheduledDispatchDecision(ctx, claimed, c.scheduleNow())
	if err != nil {
		c.releaseScheduledDispatch(ctx, claimed, token)
		return
	}
	switch {
	case plan.run:
		c.dispatchClaimedScheduledRun(plan.task, claimed, token, true)
	case plan.skip:
		if err := c.recordScheduledDispatchSkip(ctx, plan.task, claimed, plan.skipReason, plan.skipEnded); err != nil {
			c.releaseScheduledDispatch(ctx, claimed, token)
			return
		}
		if err := c.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			c.host.Logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
		}
	default:
		if err := c.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			c.host.Logf("drop scheduled dispatch %s: %v", claimed.ID, err)
		}
	}
}

func (c *Component) dispatchClaimedScheduledRun(cur Task, w DelayedWait, token string, restored bool) {
	d := w.Dispatch
	runNow := d.StartedAt
	if restored {
		if now := c.scheduleNow().UTC(); now.After(runNow) {
			runNow = now
		}
	}
	tracker := &scheduledDispatchTracker{waitID: w.ID, token: token}
	_, _ = c.runTaskTracked(cur, d.Due, runNow, false, false, tracker)
	if !tracker.watching {
		if err := c.CompleteDelayedWait(context.Background(), w.ID, token); err != nil {
			c.host.Logf("finish scheduled dispatch %s: %v", w.ID, err)
		}
	}
}

func (c *Component) releaseScheduledDispatch(ctx context.Context, w DelayedWait, token string) {
	if ctx.Err() != nil {
		return
	}
	nextAt := DelayedWaitRetryAt()
	released, err := c.releaseDelayedWait(ctx, w.ID, token, nextAt)
	if err != nil {
		c.host.Logf("retain scheduled dispatch %s: %v", w.ID, err)
		time.AfterFunc(DelayedWaitRecoveryDelay, func() { c.releaseScheduledDispatch(db.Background(c.host.RunCtx()), w, token) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		go c.runScheduledDispatch(ctx, w, Task{}, true)
	}
}

func (c *Component) rearmScheduledDispatch(ctx context.Context, w DelayedWait, why error) {
	if ctx.Err() != nil {
		return
	}
	c.host.Logf("scheduled dispatch %s: %v", w.ID, why)
	nextAt := DelayedWaitRetryAt()
	rescheduled, err := c.RescheduleDelayedWait(ctx, w, nextAt, false)
	if err != nil {
		c.host.Logf("rearm scheduled dispatch %s: %v", w.ID, err)
		time.AfterFunc(DelayedWaitRecoveryDelay, func() { c.rearmScheduledDispatch(db.Background(c.host.RunCtx()), w, why) })
		return
	}
	if !rescheduled {
		return
	}
	w.At = nextAt
	go c.runScheduledDispatch(ctx, w, Task{}, true)
}

func (c *Component) recordScheduledDispatchSkip(ctx context.Context, cur Task, w DelayedWait, reason string, ended bool) error {
	d := w.Dispatch
	at := c.scheduleNow().UTC()
	if at.Before(d.StartedAt) {
		at = d.StartedAt
	}
	due := d.Due
	if ended && !cur.Until.IsZero() {
		due = cur.Until.UTC()
	}
	run := ScheduleRun{
		ID:     "run_" + w.ID,
		Kind:   cur.Kind(),
		RefID:  cur.ID,
		Title:  cur.Label(),
		Due:    due,
		At:     at,
		Status: RunSkipped,
		Error:  reason,
		Ended:  ended,
		Of:     d.StartedAt,
	}
	_, err := c.recordRecoveredDispatchRun(ctx, run, ended)
	return err
}

// recordRecoveredDispatchRun persists a recovered skip or delivery_unknown outcome idempotently by run.ID, returning
// an error if either assistant.tasks or assistant.runs could not be persisted so recovery retries cleanly.
func (c *Component) recordRecoveredDispatchRun(ctx context.Context, r ScheduleRun, disableTask bool) (bool, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(sc.Runs, func(x ScheduleRun) bool { return x.ID == r.ID })
	wasOK := false
	if i < 0 {
		sc.Runs = append(sc.Runs, r)
		sc.Runs = trimRuns(sc.Runs, sc.Tasks)
		i = len(sc.Runs) - 1
	} else {
		wasOK = sc.Runs[i].Status == RunOK
		sc.Runs[i].Status, sc.Runs[i].Error = r.Status, r.Error
		if r.DeliveryUnknown {
			sc.Runs[i].DeliveryUnknown = true
		}
		if r.Ended {
			sc.Runs[i].Ended = true
		}
	}
	if j := sc.IndexLocked(r.RefID); j >= 0 && (r.Of.IsZero() || !sc.Tasks[j].LastRun.After(r.Of)) {
		if disableTask {
			sc.Tasks[j].Enabled = false
			sc.Tasks[j].DisabledAt = r.At.UTC()
		}
		sc.Tasks[j].ended(r.Status, r.Error, r.Of)
	}
	streakTask, streakN, streak := StreakToldLocked(sc, i, wasOK)
	streakRun := sc.Runs[i]
	saveErr := c.SaveLocked(sc, sc.Tasks)
	if c.host.Store() != nil {
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := c.saveRunsLocked(pctx, sc); err != nil {
			c.host.Logf("save schedule runs: %v", err)
			if saveErr == nil {
				saveErr = err
			}
		}
		cancel()
	}
	sc.Mu.Unlock()
	c.host.SnapshotOld()
	c.BroadcastSchedule()
	if saveErr != nil {
		return false, saveErr
	}
	return streak && c.PushStreak(streakTask, streakN, streakRun), nil
}

// recoverClaimedScheduledDispatch handles a dispatch that was claimed by an earlier manager before a restart. If
// assistant.runs already holds the occurrence, it either rebuilds the watcher (active ok run) or clears the wait
// (already terminal). Otherwise delivery is uncertain: it fences the claim, records delivery_unknown, notifies, and
// never sends again.
func (c *Component) recoverClaimedScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("recover claimed scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	existing, foundRun := findScheduledOccurrenceRun(sc.Runs, d)
	sc.Mu.Unlock()

	if foundRun {
		if existing.Status == RunOK && existing.MachineID != "" && existing.SessionID != "" {
			existing.Of = d.StartedAt
			machineName := ""
			if m, ok := c.host.Device(ctx, existing.MachineID); ok {
				machineName = m.Name
			}
			updated, upgraded, err := c.upgradeClaimedScheduledDispatchToWatching(ctx, w.ID, w.Claim, existing, machineName)
			if err != nil {
				c.host.Logf("upgrade scheduled dispatch %s to watching: %v", w.ID, err)
				return false
			}
			if !upgraded {
				return true
			}
			return c.recoverScheduledDispatchWatch(ctx, updated)
		}
		if err := c.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
			c.host.Logf("clear already-recorded scheduled dispatch %s: %v", w.ID, err)
			return false
		}
		return true
	}

	found, err := c.markScheduledDispatchUnknown(ctx, w.ID, w.Claim)
	if err != nil {
		c.host.Logf("fence unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !found {
		return true
	}
	return c.recoverUnknownScheduledDispatch(ctx, w)
}

func (c *Component) recoverUnknownScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	task := Task{
		ID:        d.TaskID,
		Title:     d.Title,
		Repeat:    d.Repeat,
		MachineID: d.MachineID,
		SessionID: d.SessionID,
		Space:     d.Space,
		Facts:     d.Facts,
		Report:    d.Report,
		PageID:    d.PageID,
	}
	if sc, err := c.LockedSchedule(ctx); err == nil {
		if i := sc.IndexLocked(d.TaskID); i >= 0 {
			task = sc.Tasks[i]
		}
		sc.Mu.Unlock()
	}
	body := i18n.T(c.host.Lang(ctx), "assistant-schedule.dispatch_unknown")
	at := c.scheduleNow().UTC()
	if at.Before(d.StartedAt) {
		at = d.StartedAt
	}
	run := ScheduleRun{
		ID:              "run_" + w.ID,
		Kind:            d.Kind,
		RefID:           d.TaskID,
		Title:           task.Label(),
		Due:             d.Due,
		At:              at,
		Status:          RunFailed,
		Error:           body,
		DeliveryUnknown: true,
		Of:              d.StartedAt,
	}
	streak, err := c.recordRecoveredDispatchRun(ctx, run, false)
	if err != nil {
		c.host.Logf("record unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if task.PageID != "" {
		c.host.PageStatusChanged(task.PageID)
	} else if !streak {
		c.NotifyScheduleFailed(ctx, task, run, nil, body)
	}
	if err := c.finishUnknownScheduledDispatch(context.Background(), w.ID, w.Claim); err != nil {
		c.host.Logf("finish unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	return true
}

// recoverScheduledDispatchWatch rebuilds watchScheduledRun for a delivered scheduled run whose watcher was interrupted
// by a manager restart, or cleans up the watch record if the run already finished or expired.
func (c *Component) recoverScheduledDispatchWatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil || d.RunID == "" {
		return true
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("recover scheduled watcher %s: %v", w.ID, err)
		return false
	}
	var run ScheduleRun
	runFound := false
	if idx := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == d.RunID }); idx >= 0 {
		run = sc.Runs[idx]
		runFound = true
	}
	task := Task{
		ID:        d.TaskID,
		Title:     d.Title,
		Repeat:    d.Repeat,
		MachineID: d.MachineID,
		SessionID: d.SessionID,
		Space:     d.Space,
		Facts:     d.Facts,
		Report:    d.Report,
		PageID:    d.PageID,
	}
	if idx := sc.IndexLocked(d.TaskID); idx >= 0 {
		task = sc.Tasks[idx]
	}
	sc.Mu.Unlock()

	if runFound && run.Status != RunOK {
		if err := c.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, d.RunID); err != nil {
			c.host.Logf("clear completed scheduled watcher %s: %v", w.ID, err)
			return false
		}
		return true
	}
	if !runFound {
		run = ScheduleRun{
			ID:           d.RunID,
			Kind:         d.Kind,
			RefID:        d.TaskID,
			Title:        task.Label(),
			Due:          d.Due,
			At:           d.RunAt,
			Status:       RunOK,
			MachineID:    d.RunMachineID,
			SessionID:    d.RunSessionID,
			Conversation: d.RunConversation,
			Of:           d.RunOf,
		}
	} else {
		run.Of = d.RunOf
	}
	if w.Kind == DelayedScheduledRetry {
		run.Retried = true
	}
	run.NoticeOrigin = failureNoticeOrigin{MachineID: d.MachineID, SessionID: d.SessionID}
	run.NoticeOriginSet = true
	task.promptRunID = d.PromptRunID
	task.QuietOK = d.QuietOK

	dev := assistantwire.Device{ID: run.MachineID, Name: d.RunMachineName}
	if m, ok := c.host.Device(ctx, run.MachineID); ok {
		dev = m
	}
	remaining := RunWatchTimeout
	if !run.At.IsZero() {
		remaining = RunWatchTimeout - c.scheduleNow().Sub(run.At)
	}
	if remaining <= 0 || run.MachineID == "" || run.SessionID == "" {
		if err := c.recordScheduledWatchUnknown(ctx, task, run, &dev); err != nil {
			c.host.Logf("record expired scheduled watcher %s: %v", w.ID, err)
			return false
		}
		if err := c.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, run.ID); err != nil {
			c.host.Logf("clear expired scheduled watcher %s: %v", w.ID, err)
			return false
		}
		return true
	}
	if d.StateRunKey != "" && task.Repeat != RepeatOnce && task.StateNote.Rev() == d.StateRevision {
		openedAt := run.At
		if openedAt.IsZero() {
			openedAt = c.scheduleNow()
		}
		c.restoreTaskStateDraft(d.StateRunKey, openedAt)
		task.StateRunKey = d.StateRunKey
	}
	go c.WatchScheduledRun(run, task, dev, ScheduledRunWatch{
		waitID:  w.ID,
		token:   w.Claim,
		rebuilt: true,
		Timeout: remaining,
	})
	return true
}
