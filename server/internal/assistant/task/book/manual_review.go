package book

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// ManualReviewSlot belongs to the original task. Only the supervisor can
// record a task verdict. The reviewer's result is advisory.
type ManualReviewSlot struct {
	ID           string    `json:"id"`
	State        string    `json:"state"`
	MachineID    string    `json:"machine_id,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	OfflineSince time.Time `json:"offline_since,omitzero"`
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at,omitzero"`
	Report       string    `json:"report,omitempty"`
	Verdict      string    `json:"verdict,omitempty"`
	DecidedAt    time.Time `json:"decided_at,omitzero"`
}

const ManualVia = "manual_review:"

func (v *Supervision) CanReview() error {
	if v == nil || v.Supervisor == "" {
		return errors.New("manual review requires a supervised parent task")
	}
	consecutive := 0
	for i := len(v.ReviewSlots) - 1; i >= 0; i-- {
		slot := v.ReviewSlots[i]
		if slot.State == "running" {
			return errors.New("REVIEW_SLOT_BUSY: the parent already has a running review")
		}
		if slot.State == "failed" && slot.DecidedAt.IsZero() {
			continue
		}
		if slot.Verdict != ReviewRework {
			break
		}
		consecutive++
		if consecutive >= 2 {
			return errors.New("REVIEW_ROUND_CAP_REACHED: two consecutive reviews requested rework")
		}
	}
	return nil
}

func (v *Supervision) RunningReview(id string) *ManualReviewSlot {
	if v != nil && len(v.ReviewSlots) > 0 {
		slot := &v.ReviewSlots[len(v.ReviewSlots)-1]
		if slot.ID == id && slot.State == "running" {
			return slot
		}
	}
	return nil
}

// DecideReview records the supervisor's verdict with the same write as the
// task review. Repeated delivery attempts cannot count as another round.
func (v *Supervision) DecideReview(verdict string, at time.Time) {
	if len(v.ReviewSlots) == 0 || (verdict != ReviewRework && verdict != ReviewAccepted) {
		return
	}
	slot := &v.ReviewSlots[len(v.ReviewSlots)-1]
	if slot.State == "failed" || !slot.DecidedAt.IsZero() || at.Before(slot.StartedAt) {
		return
	}
	slot.Verdict, slot.DecidedAt = verdict, at
}

func (v *Supervision) ManualRework() bool {
	if len(v.ReviewSlots) == 0 || len(v.Reviews) == 0 {
		return false
	}
	slot := v.ReviewSlots[len(v.ReviewSlots)-1]
	return !slot.DecidedAt.IsZero() && slot.Verdict == ReviewRework && slot.DecidedAt.Equal(v.Reviews[len(v.Reviews)-1].At)
}

func (s *ManualReviewSlot) Finish(text string, at time.Time) {
	s.Report, s.EndedAt, s.State = text, at, "completed"
	// Only an explicit verdict at the beginning counts. Do not interpret
	// mentions of previous verdicts in quoted findings as decisions.
	if !s.DecidedAt.IsZero() {
		return
	}
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	clean := func(x string) string { return strings.Trim(x, " #*_`\t\r") }
	label, rest, hasLabel := strings.Cut(clean(line), ":")
	if hasLabel && strings.EqualFold(clean(label), "verdict") {
		line = rest
	}
	token, _, _ := strings.Cut(clean(line), ":")
	switch strings.ToUpper(clean(token)) {
	case "REWORK", "CHANGES_REQUESTED":
		s.Verdict = ReviewRework
	case "APPROVE", "ACCEPTED", "PASS", "PASS_WITH_MINOR", "APPROVE_WITH_MINOR":
		s.Verdict = ReviewAccepted
	}
}

// Older managers rewrite every supervision column from typed values. Only
// owner_work is private, keyed by session and preserved without triggering a
// review, a wait or a finding. Reserve a non-addressable key (empty machine)
// with no assignment or owner instruction. The versioned payload must be in
// the known session_id field because old encoders discard unknown properties.
const slotRecordPrefix = ManualVia + "v1:"

func (v *Supervision) privateWorkJSON() json.RawMessage {
	work := v.OwnerWork
	if len(v.ReviewSlots) > 0 {
		payload, _ := json.Marshal(v.ReviewSlots)
		work = append(slices.Clip(work), OwnerSessionWork{SessionID: slotRecordPrefix + string(payload)})
	}
	if len(work) == 0 {
		return json.RawMessage("[]")
	}
	raw, _ := json.Marshal(work)
	return raw
}

func (v *Supervision) restorePrivateWork(raw json.RawMessage) {
	var work []OwnerSessionWork
	if json.Unmarshal(raw, &work) != nil {
		return
	}
	v.OwnerWork = slices.DeleteFunc(work, func(w OwnerSessionWork) bool {
		payload, ok := strings.CutPrefix(w.SessionID, slotRecordPrefix)
		if !ok || w.MachineID != "" || w.Instruction != nil || !w.AssignedAt.IsZero() {
			return false
		}
		var slots []ManualReviewSlot
		if json.Unmarshal([]byte(payload), &slots) != nil {
			return false
		}
		v.ReviewSlots = slots
		return true
	})
}

func (v *Supervision) HasRunningReview() bool {
	return v != nil && len(v.ReviewSlots) > 0 && v.ReviewSlots[len(v.ReviewSlots)-1].State == "running"
}
