package assistant

import "time"

// What the conversation switch book keeps of the automatic batches the root's fallbacks open: the mark each batch
// carries (the usage-limit fallback's, limit_fallback.go; the cross-machine failover's, machine_fallback.go; the idle
// fresh_segment rotation's, auto_fresh_segment.go), and what the book reads of a usage-limit fallback's mark itself: when
// it is due again, whether its continuation is still to hand over and which epoch its forward switch left.

// limitFallbackRecheck: how long a restore waits again while its original launcher still shows a failure with no later
// reset known, or its plan could not be read.
const limitFallbackRecheck = 15 * time.Minute

// conversationSwitchFallback marks a backup launcher batch with one stopped conversation.
type conversationSwitchFallback struct {
	// ResetsAt is the quota reset reported by the stopped turn, or zero for a gateway failure.
	ResetsAt time.Time `json:"resets_at"`
	// RestoreAt is when to recheck the original launcher for a return.
	RestoreAt time.Time `json:"restore_at"`
	// FailedTurnAt fences a model-route or gateway fallback to its failed turn, including a refused switch or a queued replay.
	FailedTurnAt time.Time `json:"failed_turn_at,omitzero"`
	// ReturnRepeats counts quick recurrences after automatic returns.
	ReturnRepeats int `json:"return_repeats,omitempty"`
	// ContinueID is the continuation's client_msg_id. Continued: it was handed over, the owner spoke first, or it
	// was given up after limitFallbackContinueTries tries.
	ContinueID    string `json:"continue_id"`
	Continued     bool   `json:"continued,omitempty"`
	ContinueTries int    `json:"continue_tries,omitempty"`
	// RestoreBatch is the batch that restores this one, once made. Done: nothing more to do (restore made, nothing
	// moved, or nothing left to restore).
	RestoreBatch string `json:"restore_batch,omitempty"`
	Done         bool   `json:"done,omitempty"`
}

// conversationSwitchMachineFallback marks a batch opened by automatic cross-machine failover.
type conversationSwitchMachineFallback struct {
	SourceMachine string `json:"source_machine"`
	TargetMachine string `json:"target_machine"`
	Drained       bool   `json:"drained,omitempty"`
}

// conversationSwitchAutoFresh marks a batch opened by automatic idle fresh_segment rotation.
type conversationSwitchAutoFresh struct {
	Reason  string `json:"reason,omitempty"`
	Settled bool   `json:"settled,omitempty"`
}

// The forward operation activated the backup at its persisted expected epoch plus one. An explicit switch
// away and back can select identical settings, but it cannot recreate that epoch. Check at dispatch, including
// for a restore batch a previous manager version already queued.
func limitFallbackOwnsEpoch(state *conversationSwitchState, forwardID string, epoch int64) bool {
	for i := range state.Batches {
		b := &state.Batches[i]
		if b.ID == forwardID {
			return b.Fallback != nil && len(b.Items) == 1 && b.Items[0].Outcome == conversationSwitchSwitched && epoch == b.Items[0].epochAfter()
		}
	}
	return false
}

// limitFallbackPending: a fallback batch still has its continuation to hand over, which no item state shows.
func limitFallbackPending(state conversationSwitchState) bool {
	for _, b := range state.Batches {
		if fb := b.Fallback; fb != nil && !fb.Done && !fb.Continued && len(b.Items) == 1 &&
			(b.Items[0].Outcome == conversationSwitchSwitching || b.Items[0].Outcome == conversationSwitchSwitched) {
			return true
		}
	}
	return false
}

// limitFallbackDeadline bounds how long a forward switch can wait in the busy queue.
func (b conversationSwitchBatch) limitFallbackDeadline() time.Time {
	if !b.Fallback.FailedTurnAt.IsZero() {
		return b.CreatedAt.Add(limitFallbackRecheck)
	}
	return b.Fallback.ResetsAt
}

// limitFallbackDue is the earliest restore or queued-switch deadline, or zero when none waits.
func limitFallbackDue(state conversationSwitchState) time.Time {
	var due time.Time
	for _, b := range state.Batches {
		fb := b.Fallback
		if fb == nil || fb.Done || len(b.Items) != 1 {
			continue
		}
		at := fb.RestoreAt
		if b.Items[0].Outcome == conversationSwitchQueued {
			at = b.limitFallbackDeadline()
		}
		if due.IsZero() || at.Before(due) {
			due = at
		}
	}
	return due
}
