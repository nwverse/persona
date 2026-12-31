package book

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const AutoRunning = "running"

// SourceReview is the todo_agents source of a reviewer.
const SourceReview = "review"

// AutoReview is one independent review run, as the ledger keeps it and the apps get it.
type AutoReview struct {
	ID               string                          `json:"id"` // rv_<hex>: the reviewer's todo_agents via
	State            string                          `json:"state"`
	Work             string                          `json:"work"`
	Round            int                             `json:"round"`
	Judged           string                          `json:"judged,omitempty"`
	MachineID        string                          `json:"machine_id"`
	Cwd              string                          `json:"cwd"`
	RepoRoot         string                          `json:"repo_root,omitempty"`
	OtherRepos       []string                        `json:"other_repos,omitempty"`
	SessionID        string                          `json:"session_id,omitempty"`
	Worktree         string                          `json:"worktree,omitempty"`
	Launcher         string                          `json:"launcher,omitempty"`
	Model            string                          `json:"model,omitempty"`
	Effort           string                          `json:"effort,omitempty"`
	WorkerLauncher   string                          `json:"worker_launcher,omitempty"`
	WorkerModel      string                          `json:"worker_model,omitempty"`
	SameModelWarning bool                            `json:"same_model_warning,omitempty"`
	StartedAt        time.Time                       `json:"started_at"`
	DeadlineAt       time.Time                       `json:"deadline_at,omitzero"`
	EndedAt          *time.Time                      `json:"ended_at,omitempty"`
	Outcome          assistantwire.AutoReviewOutcome `json:"outcome,omitempty"`
	Findings         string                          `json:"findings,omitempty"`
	Count            int                             `json:"count"`
	Blocking         int                             `json:"blocking"`
	ReworkRound      int                             `json:"rework_round,omitempty"`
	assistantwire.ReworkState
	Turns       int    `json:"turns,omitempty"`
	ToolCalls   int    `json:"tool_calls,omitempty"`
	DedupJoined bool   `json:"dedup_joined,omitempty"`
	Error       string `json:"error,omitempty"`

	// HeadSHA and the Diff fields record the scope git.review reported when the run collected its input, not that a
	// reviewer read it: a run that then failed to start or was cancelled keeps them. Nothing decides on them. HeadSHA is
	// empty before the first commit, DiffDigest also covers uncommitted edits on top of HeadSHA, and the counts are of
	// the listed files. All are empty on a run that ended before they were recorded and on a ledger stored without them.
	HeadSHA     string `json:"head_sha,omitempty"`
	DiffDigest  string `json:"diff_digest,omitempty"`
	DiffFiles   int    `json:"diff_files,omitempty"`
	DiffAdded   int    `json:"diff_added,omitempty"`
	DiffDeleted int    `json:"diff_deleted,omitempty"`

	WorkerSessionID string `json:"-"`
}

// RecordChange records what the run was given to review: the repository it resolved to (repoRoot, empty when it is the
// run's own folder), the other changed ones it leaves out, and the change's identity in key and size in rev.
func (a *AutoReview) RecordChange(repoRoot string, otherRepos []string, key assistantwire.CodeReviewKey, rev proto.GitReview) {
	a.RepoRoot = cmp.Or(repoRoot, a.RepoRoot)
	if len(otherRepos) > 0 {
		a.OtherRepos = slices.Clone(otherRepos)
	}
	a.HeadSHA, a.DiffDigest = key.HeadSHA, key.DiffDigest
	a.DiffFiles, a.DiffAdded, a.DiffDeleted = codereview.DiffStat(rev)
}

func (a *AutoReview) ViewInput(todoID string, now time.Time) assistantwire.AutoReviewViewInput {
	if a == nil {
		return assistantwire.AutoReviewViewInput{}
	}
	return assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID(todoID), RunState: assistantwire.AutoReviewRunState(a.State),
		Outcome: a.Outcome, Launcher: a.Launcher, Model: a.Model,
		WorkerLauncher: a.WorkerLauncher, WorkerModel: a.WorkerModel, SameModelWarning: a.SameModelWarning,
		ReviewID: assistantwire.AutoReviewID(a.ID), StartedAt: a.StartedAt, DeadlineAt: a.DeadlineAt, Now: now, ReworkStartedAt: a.ReworkStartedAt,
		Count: a.Count, Blocking: a.Blocking, ReworkRound: a.ReworkRound,
		Turns: a.Turns, ToolCalls: a.ToolCalls, FailureText: a.Error, Findings: a.Findings, FindingsTruncated: codereview.FindingsHaveCutMarker(a.Findings), DedupJoined: a.DedupJoined,
	}
}

// StoredAutoReview adds the internal source session to the existing ledger JSON.
type StoredAutoReview struct {
	AutoReview
	WorkerSessionID string `json:"worker_session_id,omitempty"`
}
