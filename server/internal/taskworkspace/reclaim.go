package taskworkspace

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Retention = assistantwire.WorkspaceRetention
type RetentionSetting = assistantwire.WorkspaceRetentionSetting
type ReclaimWindow = assistantwire.WorkspaceReclaimWindow
type MergeProof = repositorywire.WorkspaceMergeProof
type ReclaimClaim = repositorywire.WorkspaceReclaimClaim
type ReclaimRequest = repositorywire.WorkspaceReclaimRequest

const (
	RetentionOff          = assistantwire.WorkspaceRetentionOff
	RetentionImmediate    = assistantwire.WorkspaceRetentionImmediate
	RetentionSettingKey   = assistantwire.WorkspaceRetentionSettingKey
	MaxRetentionHours     = assistantwire.MaxWorkspaceRetentionHours
	ReclaimMethod         = "reclaim"
	ReclaimPreviewMethod  = "reclaim-preview"
	ReclaimSelectedMethod = "reclaim-selected"
)

func RetentionFromLegacy(hours *int) Retention {
	return assistantwire.WorkspaceRetentionFromLegacy(hours)
}

// ReclaimCandidate is a workspace revision tied to one completion.
type ReclaimCandidate struct {
	record   Record
	closedAt time.Time
}

func NewReclaimCandidate(record Record, closedAt time.Time) ReclaimCandidate {
	return ReclaimCandidate{record: record, closedAt: closedAt}
}

func (c ReclaimCandidate) Snapshot() (Record, time.Time) { return c.record, c.closedAt }

// StorageTask is the Manager's view of a receipt's workspace and task.
type StorageTask struct {
	record      *Record
	title       string
	closedAt    time.Time
	reopenEpoch int64
	merges      []MergeProof
}

func NewStorageTask(r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) StorageTask {
	return StorageTask{r, title, closedAt, reopenEpoch, merges}
}

func (s StorageTask) Snapshot() (r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) {
	return s.record, s.title, s.closedAt, s.reopenEpoch, s.merges
}

// ClaimAttempt gives both claim modes their positive Node attempt number.
func ClaimAttempt(r Record) int64 {
	return max(r.ReclaimClaim.Attempt, -r.ReclaimClaim.Attempt)
}

// ReclaimFailures belongs to one completion. Reopening and closing the task
// starts a new retry budget without changing the workspace lifecycle state.
type ReclaimFailures struct {
	ClosedAt   time.Time `json:"closed_at"`
	Count      int       `json:"count"`
	DeadLetter bool      `json:"dead_letter,omitempty"`
}

const reclaimFailureLimit = 8

func (r Record) ReclaimPaused(closed time.Time) bool {
	f := r.ReclaimFailures
	return r.ReclaimClaim == nil && f != nil && f.ClosedAt.Equal(closed) && f.DeadLetter
}

// Pending claims must keep replaying until the Node acknowledges the fence.
func (r *Record) TrackReclaimResult(closed time.Time) {
	if r.ReclaimClaim != nil {
		return
	}
	if r.ReclaimError == nil || r.ReclaimError.Code == "reclaim_cancelled" {
		r.ReclaimFailures = nil
		return
	}
	f := r.ReclaimFailures
	if f == nil || !f.ClosedAt.Equal(closed) {
		f = &ReclaimFailures{ClosedAt: closed}
	}
	f.Count++
	f.DeadLetter = f.Count >= reclaimFailureLimit
	r.ReclaimFailures = f
}
