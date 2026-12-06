package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
)

// DelayedWaitsKey holds only work that must outlive this manager process. The scheduler and task ledger remain the
// authorities for whether an item is still due; these records preserve its original deadline and claim.
const DelayedWaitsKey = "assistant.delayed_waits"
const DelayedWaitRecoveryDelay = time.Second

type delayedWaitKind string

const (
	DelayedScheduledRetry    delayedWaitKind = "scheduled_usage_limit_retry"
	DelayedScheduledDispatch delayedWaitKind = "scheduled_run_dispatch"
	DelayedReceiptRecheck    delayedWaitKind = "task_receipt_recheck"
	DelayedFanoutWake        delayedWaitKind = "conversation_fanout_wake"
)

type DelayedWait struct {
	ID       string                `json:"id"`
	Kind     delayedWaitKind       `json:"kind"`
	At       time.Time             `json:"at"`
	Claim    string                `json:"claim,omitempty"`
	Unknown  bool                  `json:"unknown,omitempty"`
	Retry    *ScheduledLimitRetry  `json:"retry,omitempty"`
	Dispatch *ScheduledRunDispatch `json:"dispatch,omitempty"`
	Receipt  *receiptRecheck       `json:"receipt,omitempty"`
	Fanout   *fanoutWake           `json:"fanout,omitempty"`
	// Replace is local-only: persistence superseded an older binding, so its earlier map entry must not block this timer.
	Replace bool `json:"-"`
}

type DelayedWaitDoc struct {
	Revision int64         `json:"revision"`
	Waits    []DelayedWait `json:"waits"`
}

func (d *DelayedWaitDoc) RevisionNumber() int64     { return d.Revision }
func (d *DelayedWaitDoc) SetRevisionNumber(n int64) { d.Revision = n }

// fanoutWake is the durable payload of a delayedFanoutWake wait in assistant.delayed_waits (#14352).
type fanoutWake struct {
	Sender    string `json:"sender"`
	Target    string `json:"target"`
	MachineID string `json:"machine_id,omitempty"`
}

// receiptRecheck binds a delayed look to the exact task-agent association that needed it. A session later linked to
// another task, or the same task reopened for another stretch, must not inherit the old look.
type receiptRecheck struct {
	MachineID  string     `json:"machine_id"`
	SessionID  string     `json:"session_id"`
	TodoID     string     `json:"todo_id"`
	LinkedAt   time.Time  `json:"linked_at"`
	ReopenedAt *time.Time `json:"reopened_at,omitempty"`
}

// FanoutWakeFor is the payload of a fanout wake from sender to target on machine.
func FanoutWakeFor(sender, target, machine string) *fanoutWake {
	return &fanoutWake{Sender: sender, Target: target, MachineID: machine}
}

// ReceiptRecheckFor is the payload of a receipt recheck of machine's session sid, bound to no to-do yet.
func ReceiptRecheckFor(machine, sid string) *receiptRecheck {
	return &receiptRecheck{MachineID: machine, SessionID: sid}
}

var errDelayedWaitStore = scheduledrun.ErrStore

type DelayedWaitCAS = scheduledrun.CASStore

// UpdateDelayedWaits serializes local writers and uses the setting revision to fence other managers. repositorystore
// exposes the database's CompareSetting; the PutSetting fallback keeps small test stores compatible.
func (c *Component) UpdateDelayedWaits(ctx context.Context, change func(*DelayedWaitDoc) (bool, error)) error {
	return scheduledrun.UpdateCAS(ctx, c.host.Store(), &c.delayedMu, DelayedWaitsKey,
		func() *DelayedWaitDoc { return &DelayedWaitDoc{} }, change)
}

func (c *Component) ReadDelayedWaits(ctx context.Context) (DelayedWaitDoc, error) {
	var doc DelayedWaitDoc
	st := c.host.Store()
	if st == nil {
		return doc, errDelayedWaitStore
	}
	_, err := st.Setting(ctx, DelayedWaitsKey, &doc)
	return doc, err
}

func (c *Component) PersistScheduledRetry(ctx context.Context, w DelayedWait) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for _, existing := range doc.Waits {
			if existing.ID == w.ID {
				return false, nil
			}
		}
		doc.Waits = append(doc.Waits, w)
		return true, nil
	})
}

// RescheduleDelayedWait persists a backoff before its local timer is armed. The expected deadline and pending state
// fence newer claims; a missing row is recreated only while the initial persist is still unacknowledged.
func (c *Component) RescheduleDelayedWait(ctx context.Context, w DelayedWait, nextAt time.Time, allowInsert bool) (rescheduled bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		rescheduled = false
		for i := range doc.Waits {
			existing := &doc.Waits[i]
			if existing.ID != w.ID {
				continue
			}
			if existing.Claim != "" || existing.Unknown || !existing.At.Equal(w.At) {
				return false, nil
			}
			existing.At = nextAt
			rescheduled = true
			return true, nil
		}
		if !allowInsert {
			return false, nil
		}
		w.At = nextAt
		doc.Waits = append(doc.Waits, w)
		rescheduled = true
		return true, nil
	})
	return rescheduled, err
}

// PersistReceiptRecheck keeps one earliest pending look per agent and binding. A new task/reopen generation replaces
// its older pending look and marks the local timer to replace its map entry too. A claimed look is separate: its handler
// may schedule the next look without the old completion deleting it. arm is false only for a duplicate of a running look.
func (c *Component) PersistReceiptRecheck(ctx context.Context, w DelayedWait) (selected DelayedWait, arm bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		selected, arm = DelayedWait{}, false
		earliest := -1
		for i, existing := range doc.Waits {
			if existing.ID == w.ID && existing.Claim != "" {
				selected = existing
				return false, nil
			}
			if existing.Kind == DelayedReceiptRecheck && existing.Claim == "" && sameReceiptBinding(existing, w) &&
				(earliest < 0 || existing.At.Before(doc.Waits[earliest].At)) {
				earliest = i
			}
		}
		if earliest >= 0 && !doc.Waits[earliest].At.After(w.At) {
			selected = doc.Waits[earliest]
			arm = true
			return false, nil
		}
		kept := doc.Waits[:0]
		superseded := false
		for _, existing := range doc.Waits {
			if existing.Kind == DelayedReceiptRecheck && existing.Claim == "" && sameReceiptAgent(existing, w) {
				superseded = superseded || !sameReceiptBinding(existing, w)
				continue
			}
			kept = append(kept, existing)
		}
		doc.Waits = append(kept, w)
		selected, arm = w, true
		selected.Replace = superseded
		return true, nil
	})
	return selected, arm, err
}

func sameReceiptAgent(a, b DelayedWait) bool {
	return a.Receipt != nil && b.Receipt != nil && a.Receipt.MachineID == b.Receipt.MachineID &&
		a.Receipt.SessionID == b.Receipt.SessionID
}

func sameReceiptBinding(a, b DelayedWait) bool {
	return sameReceiptAgent(a, b) && a.Receipt.TodoID == b.Receipt.TodoID &&
		a.Receipt.LinkedAt.Equal(b.Receipt.LinkedAt) && sameOptionalTime(a.Receipt.ReopenedAt, b.Receipt.ReopenedAt)
}

func (c *Component) ClaimDelayedWait(ctx context.Context, id, token string, now time.Time) (claimed DelayedWait, ok bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		claimed, ok = DelayedWait{}, false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID != id {
				continue
			}
			claimed = *w
			if w.Claim != "" || w.Unknown || w.At.After(now) {
				return false, nil
			}
			w.Claim = token
			claimed, ok = *w, true
			return true, nil
		}
		return false, nil
	})
	return claimed, ok, err
}

// CompleteDelayedWait cannot remove a newer claim or a claim recovery has marked unknown.
func (c *Component) CompleteDelayedWait(ctx context.Context, id, token string) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.ID == id && w.Claim == token && !w.Unknown {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

// releaseDelayedWait returns a pre-dispatch claim to pending. It is never used after dispatch starts: an ambiguous
// send outcome stays claimed for conservative recovery.
func (c *Component) releaseDelayedWait(ctx context.Context, id, token string, nextAt time.Time) (released bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		released = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.ID == id && w.Claim == token && !w.Unknown {
				w.Claim, w.At = "", nextAt
				released = true
				return true, nil
			}
		}
		return false, nil
	})
	return released, err
}

// markScheduledRetryUnknown fences an old worker before recovery records and reports its uncertain outcome.
func (c *Component) markScheduledRetryUnknown(ctx context.Context, id, token string) (found bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		found = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.Kind == DelayedScheduledRetry && w.ID == id && w.Claim == token {
				found = true
				if !w.Unknown {
					w.Unknown = true
					return true, nil
				}
				return false, nil
			}
		}
		return false, nil
	})
	return found, err
}

func (c *Component) finishUnknownScheduledRetry(ctx context.Context, id, token string) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.Kind == DelayedScheduledRetry && w.ID == id && w.Claim == token && w.Unknown {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

func (c *Component) PersistScheduledDispatches(ctx context.Context, waits []DelayedWait) error {
	if len(waits) == 0 {
		return nil
	}
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		changed := false
		for _, w := range waits {
			exists := false
			for _, existing := range doc.Waits {
				if existing.ID == w.ID {
					exists = true
					break
				}
			}
			if !exists {
				doc.Waits = append(doc.Waits, w)
				changed = true
			}
		}
		return changed, nil
	})
}

// cancelUnclaimedScheduledDispatches removes only freshly inserted, unclaimed pending dispatches when saving
// assistant.tasks fails before the runDue admission commits.
func (c *Component) cancelUnclaimedScheduledDispatches(ctx context.Context, waits []DelayedWait) error {
	if len(waits) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(waits))
	for _, w := range waits {
		ids[w.ID] = true
	}
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		kept := doc.Waits[:0]
		changed := false
		for _, w := range doc.Waits {
			if w.Kind == DelayedScheduledDispatch && ids[w.ID] && w.Claim == "" && !w.Unknown {
				changed = true
				continue
			}
			kept = append(kept, w)
		}
		if !changed {
			return false, nil
		}
		doc.Waits = kept
		return true, nil
	})
}

// markScheduledDispatchUnknown fences an old worker before recovery records and reports an uncertain dispatch.
func (c *Component) markScheduledDispatchUnknown(ctx context.Context, id, token string) (found bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		found = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.Kind == DelayedScheduledDispatch && w.ID == id && w.Claim == token && (w.Dispatch == nil || w.Dispatch.RunID == "") {
				found = true
				if !w.Unknown {
					w.Unknown = true
					return true, nil
				}
				return false, nil
			}
		}
		return false, nil
	})
	return found, err
}

func (c *Component) finishUnknownScheduledDispatch(ctx context.Context, id, token string) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if w.Kind == DelayedScheduledDispatch && w.ID == id && w.Claim == token && w.Unknown {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

// MarkScheduledRetryDispatching persists the retry occurrence before runTask can send it. If the process stops after
// recordRun but before the watching transition, recovery can find this exact retry in assistant.runs without resending.
func (c *Component) MarkScheduledRetryDispatching(ctx context.Context, id, token string, d *ScheduledRunDispatch) (marked bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		marked = false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if w.Kind == DelayedScheduledRetry && w.ID == id && w.Claim == token && !w.Unknown && w.Retry != nil &&
				(w.Dispatch == nil || w.Dispatch.RunID == "") {
				w.Dispatch = d
				marked = true
				return true, nil
			}
		}
		return false, nil
	})
	return marked, err
}

// markScheduledDispatchWatching records the delivered run identity on a claimed dispatch or retry wait so a restart
// rebuilds its watcher instead of treating the claim as delivery_unknown or sending again.
func (c *Component) markScheduledDispatchWatching(ctx context.Context, id, token string, run ScheduleRun, machineName, promptRunID string, quietOK bool, stateRunKey string, stateRevision uint64) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if (w.Kind == DelayedScheduledDispatch || w.Kind == DelayedScheduledRetry) && w.ID == id && w.Claim == token && !w.Unknown && w.Dispatch != nil {
				w.Dispatch.SetWatching(run, machineName, promptRunID, quietOK, stateRunKey, stateRevision)
				return true, nil
			}
		}
		return false, nil
	})
}

// upgradeClaimedScheduledDispatchToWatching transitions a claimed dispatch whose run was already recorded as active
// before a crash into watching state so recovery rebuilds its watcher.
func (c *Component) upgradeClaimedScheduledDispatchToWatching(ctx context.Context, id, token string, run ScheduleRun, machineName string) (updated DelayedWait, ok bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		updated, ok = DelayedWait{}, false
		for i := range doc.Waits {
			w := &doc.Waits[i]
			if (w.Kind == DelayedScheduledDispatch || w.Kind == DelayedScheduledRetry) && w.ID == id && w.Claim == token && !w.Unknown && w.Dispatch != nil {
				w.Dispatch.SetWatching(run, machineName, w.Dispatch.PromptRunID, w.Dispatch.QuietOK, w.Dispatch.StateRunKey, w.Dispatch.StateRevision)
				updated, ok = *w, true
				return true, nil
			}
		}
		return false, nil
	})
	return updated, ok, err
}

func (c *Component) completeScheduledDispatchWatch(ctx context.Context, id, token, runID string) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for i, w := range doc.Waits {
			if (w.Kind != DelayedScheduledDispatch && w.Kind != DelayedScheduledRetry) || w.ID != id || w.Unknown {
				continue
			}
			matched := (w.Dispatch != nil && runID != "" && w.Dispatch.RunID == runID) || (token != "" && w.Claim == token)
			if matched {
				doc.Waits = append(doc.Waits[:i], doc.Waits[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

func (c *Component) requeueClaimedReceiptRechecks(ctx context.Context) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		changed := false
		for i := range doc.Waits {
			if (doc.Waits[i].Kind == DelayedReceiptRecheck || doc.Waits[i].Kind == DelayedFanoutWake) && doc.Waits[i].Claim != "" {
				doc.Waits[i].Claim = ""
				changed = true
			}
		}
		return changed, nil
	})
}

// PersistFanoutWake keeps one unclaimed deferred wake per (sender, target), scheduling a new one at the back of
// sender's wake queue so broadcasts stay spread out over time (#14352).
func (c *Component) PersistFanoutWake(ctx context.Context, sender, target, machine string, now time.Time) (selected DelayedWait, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		selected = DelayedWait{}
		for _, existing := range doc.Waits {
			if existing.Kind == DelayedFanoutWake && existing.Claim == "" && !existing.Unknown &&
				existing.Fanout != nil && existing.Fanout.Sender == sender && existing.Fanout.Target == target {
				selected = existing
				return false, nil
			}
		}
		at := c.host.NextFanoutSlot(c.host.FanoutSenderWindow(sender, now), doc.Waits, sender, "", time.Time{}, now)
		selected = DelayedWait{
			ID:     "fanout_" + randomHex(12),
			Kind:   DelayedFanoutWake,
			At:     at.UTC(),
			Fanout: &fanoutWake{Sender: sender, Target: target, MachineID: machine},
		}
		doc.Waits = append(doc.Waits, selected)
		return true, nil
	})
	return selected, err
}

// PersistFanoutWakeExisting persists a fallback deferred wake whose initial save failed transiently, deduplicating
// against any unclaimed wait already persisted for the same (sender, target).
func (c *Component) PersistFanoutWakeExisting(ctx context.Context, w DelayedWait) (selected DelayedWait, err error) {
	if w.Fanout == nil {
		return w, nil
	}
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		selected = DelayedWait{}
		for _, existing := range doc.Waits {
			if existing.ID == w.ID || (existing.Kind == DelayedFanoutWake && existing.Claim == "" && !existing.Unknown &&
				existing.Fanout != nil && existing.Fanout.Sender == w.Fanout.Sender && existing.Fanout.Target == w.Fanout.Target) {
				selected = existing
				return false, nil
			}
		}
		doc.Waits = append(doc.Waits, w)
		selected = w
		return true, nil
	})
	return selected, err
}

// ReleaseFanoutWakeWait returns a claimed deferred wake to pending at minAt or the next back-of-queue slot for sender.
func (c *Component) ReleaseFanoutWakeWait(ctx context.Context, w DelayedWait, token string, minAt time.Time, useQueue bool) (nextAt time.Time, released bool, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		nextAt, released = time.Time{}, false
		for i := range doc.Waits {
			cur := &doc.Waits[i]
			if cur.ID == w.ID && cur.Claim == token && !cur.Unknown {
				targetAt := minAt.UTC()
				if useQueue && cur.Fanout != nil {
					now := time.Now().UTC()
					slot := c.host.NextFanoutSlot(c.host.FanoutSenderWindow(cur.Fanout.Sender, now), doc.Waits, cur.Fanout.Sender, cur.ID, cur.At, now)
					if slot.After(targetAt) {
						targetAt = slot
					}
				}
				cur.Claim, cur.At = "", targetAt
				nextAt, released = targetAt, true
				return true, nil
			}
		}
		return false, nil
	})
	return nextAt, released, err
}

// CancelFanoutWakeWait removes unclaimed deferred wakes for (sender, target) once stillNeeded reports that no unread
// DeferredWake message from sender remains for target. Evaluated under delayedMu so a concurrent new send is never lost.
func (c *Component) CancelFanoutWakeWait(ctx context.Context, sender, target string, stillNeeded func() bool) (removed []string, err error) {
	err = c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		removed = nil
		if stillNeeded != nil && stillNeeded() {
			return false, nil
		}
		kept := doc.Waits[:0]
		for _, w := range doc.Waits {
			if w.Kind == DelayedFanoutWake && w.Claim == "" && !w.Unknown &&
				w.Fanout != nil && w.Fanout.Sender == sender && w.Fanout.Target == target {
				removed = append(removed, w.ID)
				continue
			}
			kept = append(kept, w)
		}
		if len(removed) == 0 {
			return false, nil
		}
		doc.Waits = kept
		return true, nil
	})
	return removed, err
}

// ReleaseReceiptRecheck retains uncertainty, but drops the old look when its handler already scheduled a successor.
func (c *Component) ReleaseReceiptRecheck(ctx context.Context, w DelayedWait, token string, nextAt time.Time) (bool, error) {
	released := false
	err := c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		released = false
		index := -1
		for i, other := range doc.Waits {
			if other.ID != w.ID && other.Kind == DelayedReceiptRecheck && sameReceiptAgent(other, w) {
				return false, nil
			}
			if other.ID == w.ID && other.Claim == token && !other.Unknown {
				index = i
			}
		}
		if index < 0 {
			return false, nil
		}
		doc.Waits[index].Claim = ""
		doc.Waits[index].At = nextAt
		released = true
		return true, nil
	})
	return released, err
}

// RestoreDelayedWaits re-arms exact deadlines. Receipt claims are replayable through the durable turn ledger;
// scheduled claims are not, so their recovery reports an unknown outcome instead of sending again.
func (c *Component) RestoreDelayedWaits(ctx context.Context) bool {
	c.delayedRecoveryMu.Lock()
	defer c.delayedRecoveryMu.Unlock()
	if !c.host.StoreInstalled() {
		c.delayedRestoredDone.Store(true)
		return true
	}
	if c.host.Store() == nil {
		return false
	}
	if !c.delayedReceiptsRecovered {
		if err := c.requeueClaimedReceiptRechecks(ctx); err != nil {
			c.host.Logf("restore receipt rechecks: %v", err)
			return false
		}
		c.delayedReceiptsRecovered = true
	}
	doc, err := c.ReadDelayedWaits(ctx)
	if err != nil {
		c.host.Logf("restore delayed waits: %v", err)
		return false
	}
	if c.delayedRestored == nil {
		c.delayedRestored = map[string]bool{}
	}
	restored := true
	for _, w := range doc.Waits {
		w := w
		if c.delayedRestored[w.ID] {
			continue
		}
		switch w.Kind {
		case DelayedScheduledRetry:
			if w.Retry == nil {
				continue
			}
			if w.Dispatch != nil && w.Dispatch.RunID != "" {
				if !c.recoverScheduledDispatchWatch(ctx, w) {
					restored = false
					continue
				}
				c.delayedRestored[w.ID] = true
				continue
			}
			if w.Claim != "" {
				if !c.recoverClaimedScheduledRetry(ctx, w) {
					restored = false
					continue
				}
				c.delayedRestored[w.ID] = true
				continue
			}
			c.delayedRestored[w.ID] = true
			go c.RunScheduledLimitRetry(ctx, w, true)
		case DelayedScheduledDispatch:
			if w.Dispatch == nil {
				continue
			}
			if w.Dispatch.RunID != "" {
				if !c.recoverScheduledDispatchWatch(ctx, w) {
					restored = false
					continue
				}
				c.delayedRestored[w.ID] = true
				continue
			}
			if w.Claim != "" {
				if !c.recoverClaimedScheduledDispatch(ctx, w) {
					restored = false
					continue
				}
				c.delayedRestored[w.ID] = true
				continue
			}
			if !c.restoreUnclaimedScheduledDispatch(ctx, w) {
				restored = false
				continue
			}
			c.delayedRestored[w.ID] = true
		case DelayedReceiptRecheck:
			if w.Receipt != nil && w.Claim == "" {
				c.delayedRestored[w.ID] = true
				c.host.ArmReceiptRecheck(w, true)
			}
		case DelayedFanoutWake:
			if w.Fanout != nil && w.Claim == "" {
				c.host.EnsureFanoutLoaded(ctx)
				c.delayedRestored[w.ID] = true
				c.host.ArmFanoutWake(w, true)
			}
		}
	}
	if restored {
		c.delayedRestored = nil
		c.delayedRestoredDone.Store(true)
	}
	return restored
}

// DelayedWaitsRecoveryLoop does not strand every persisted wait when the database is briefly unavailable at startup.
func (c *Component) DelayedWaitsRecoveryLoop(ctx context.Context) {
	for {
		if c.RestoreDelayedWaits(ctx) {
			select {
			case c.sched.wakeup() <- struct{}{}:
			default:
			}
			return
		}
		timer := time.NewTimer(DelayedWaitRecoveryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func DelayedWaitRetryAt() time.Time { return time.Now().Add(5 * time.Second) }
