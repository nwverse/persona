package reworkescalation

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// QualityReview is one already-recorded review in the acceptance cycle the hub
// slices (after the last accepted review / reopen). The hub fills verdict, kind and
// quality attribution from TaskReview; failureID is the stable cross-signal id when
// the review carries one (new evidence), otherwise a deterministic derivation from
// the reviewed criterion/defect fingerprint. Fields are unexported: this library
// adds no exported record.
type QualityReview struct {
	verdict       string // rework / accepted / ...
	kind          string // taskapp rework_kind
	qualityDefect bool   // QualityDefect attribution
	failureID     string // explicit stable id (work event / failure ledger)
	criterion     string // criterion or check identity the defect failed
	defectFP      string // stable defect fingerprint (normalized evidence hash)
	round         int    // total rework round, for legacy derivation
}

// NewQualityReview builds one cycle review.
func NewQualityReview(verdict, kind string, qualityDefect bool, failureID, criterion, defectFP string, round int) QualityReview {
	return QualityReview{verdict: verdict, kind: kind, qualityDefect: qualityDefect,
		failureID: failureID, criterion: criterion, defectFP: defectFP, round: round}
}

// CountQualityFailures is the authoritative de-duplicated quality-failure count for
// one acceptance cycle, including the event being evaluated. It applies the same
// classification as the ladder (a substantive_new rework only counts as quality when
// QualityDefect is set; external input and unmarked scope changes are isolated) and
// de-duplicates rows that share a failure identity.
//
// It returns the count, the distinct failure ids (explicit or derived), and complete
// which is false only when a quality row has no usable identity even after
// derivation. Callers must not upgrade on an incomplete identity: the contract
// requires stable trigger/failure ids for a handoff proposal.
func CountQualityFailures(reviews []QualityReview) (count int, ids []string, complete bool) {
	seen := map[string]bool{}
	complete = true
	for _, r := range reviews {
		if r.verdict != "rework" || !qualityAttribution(r) {
			continue
		}
		id := strings.TrimSpace(r.failureID)
		source := "explicit"
		if id == "" {
			id = DeriveFailureID(r.criterion, r.defectFP, r.kind, strconv.Itoa(r.round))
			source = "derived"
		}
		if id == "" || id == DeriveFailureID("", "", r.kind, strconv.Itoa(r.round)) {
			// No criterion/fingerprint at all: a round-only synthetic id can collide or
			// over-count across distinct defects, so flag incompleteness. The row still
			// counts once by round for the legacy ladder, but handoff identity is incomplete.
			complete = false
			id = "unknown:" + strconv.Itoa(r.round)
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
			count++
		}
		_ = source
	}
	return count, ids, complete
}

// qualityAttribution mirrors LadderKind: only an explicitly quality-marked
// substantive_new review is a quality defect; legacy unmarked history keeps its
// previous interpretation (counts toward the ladder as an unmarked round, not as a
// new quality bucket). The authoritative quality count therefore requires the mark.
func qualityAttribution(r QualityReview) bool {
	return r.qualityDefect && r.kind == "substantive_new"
}

// DeriveFailureID builds a stable cross-signal failure id from the parts the hub
// already has. Empty/unknown parts are excluded so two unrelated defects never share
// an id; the result is opaque (short sha256), never raw user text.
func DeriveFailureID(parts ...string) string {
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			clean = append(clean, p)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(clean, "\x00")))
	return "fid_" + hex.EncodeToString(sum[:])[:16]
}

// StallEvidence is the hub's trusted confirmation input for one stall stretch. It
// maps the existing detectors and supervision windows to the contract's
// stall_confirmed bit. The hub owns reading the durable handled-stretch map and the
// schedule streak; this type only applies the rule.
type StallEvidence struct {
	// Windows is the number of consecutive supervision windows that observed the
	// same stretch with unchanged evidence. The original stall policy requires two
	// rounds before escalation review.
	Windows int
	// ObservationHealthy is false when the observation source failed/unreadable; an
	// observation fault is evidence-missing, never a confirmed stall.
	ObservationHealthy bool
	// ActiveWait is true when the task is genuinely waiting on an external/owner
	// condition; waiting freezes stall accounting.
	ActiveWait bool
	// ProgressObserved is true when real progress (artifacts, findings, fixes) was
	// seen in the stretch; progress clears the stall.
	ProgressObserved bool
	// SameStretch is false when the key changed (a new stretch), so the streak resets.
	SameStretch bool
}

// Confirmed reports whether the stall may be marked confirmed. During the trial the
// evaluation still only observes; this bit is what the hub sends as
// stall_confirmed and what the sampling record carries.
func (e StallEvidence) Confirmed() bool {
	return e.SameStretch && e.ObservationHealthy && !e.ActiveWait && !e.ProgressObserved && e.Windows >= 2
}

// StallConfirmationReason explains a false confirmation for the sampling record.
func (e StallEvidence) ConfirmationReason() string {
	switch {
	case !e.SameStretch:
		return "stretch_changed_reset"
	case !e.ObservationHealthy:
		return "observation_fault_unknown"
	case e.ActiveWait:
		return "active_wait_frozen"
	case e.ProgressObserved:
		return "real_progress_cleared"
	case e.Windows < 2:
		return "single_window_unconfirmed"
	default:
		return "confirmed"
	}
}
