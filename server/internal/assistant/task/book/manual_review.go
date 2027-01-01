package book

import (
	"errors"
	"strings"
	"time"
)

// ManualReviewSlot belongs to the original task. Only the supervisor can
// record a task verdict. The reviewer's result is advisory.
type ManualReviewSlot struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	MachineID string    `json:"machine_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Report    string    `json:"report,omitempty"`
	Verdict   string    `json:"verdict,omitempty"`
	DecidedAt time.Time `json:"decided_at,omitzero"`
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
		if slot.State == "failed" {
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
	if slot.State == "running" {
		slot.State, slot.EndedAt = "completed", at
	}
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
	token, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	switch strings.ToUpper(strings.TrimSpace(strings.TrimSuffix(token, ":"))) {
	case "REWORK", "CHANGES_REQUESTED":
		s.Verdict = ReviewRework
	case "APPROVE", "ACCEPTED":
		s.Verdict = ReviewAccepted
	}
}

func (v *Supervision) HasRunningReview() bool {
	return v != nil && len(v.ReviewSlots) > 0 && v.ReviewSlots[len(v.ReviewSlots)-1].State == "running"
}
