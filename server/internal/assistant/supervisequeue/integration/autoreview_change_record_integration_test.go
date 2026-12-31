package integration_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newChangeRecordEnv(t *testing.T) (*assistant.Service, *autoReviewStore, *autoReviewHub) {
	t.Helper()
	worker := autoReviewAcceptWorker(time.Now().UTC())
	worker.LastText = "Done."
	return newAutoReviewEnv(t, worker, nil, nil)
}

func wantReviewedChange(t *testing.T, ar map[string]any, rev proto.GitReview) {
	t.Helper()
	files, added, deleted := codereview.DiffStat(rev)
	want := map[string]any{"diff_digest": codereview.DiffDigest(rev)}
	for key, n := range map[string]int{"diff_files": files, "diff_added": added, "diff_deleted": deleted} {
		if n != 0 { // a zero count is left out of the stored JSON
			want[key] = float64(n)
		}
	}
	if rev.Head != nil {
		want["head_sha"] = rev.Head.Hash
	}
	for _, key := range []string{"head_sha", "diff_digest", "diff_files", "diff_added", "diff_deleted"} {
		if ar[key] != want[key] {
			t.Errorf("%s = %v, want %v", key, ar[key], want[key])
		}
	}
}

// Each run's ledger names the change it was given, and the next run replaces it with its own.
func TestAutoReviewRecordsTheReviewedChange(t *testing.T) {
	svc, st, hub := newChangeRecordEnv(t)
	round := func(prev any, head string, added int, findings, state string) map[string]any {
		t.Helper()
		rev := proto.GitReview{Root: arWorktree, Scope: proto.ReviewBranch, Base: proto.GitReviewBase{Hash: "base"},
			Head:  &proto.GitReviewHead{Hash: strings.Repeat(head, 40), Short: strings.Repeat(head, 7)},
			Files: []proto.GitReviewFile{{Path: "auth.go", Status: "modified", Added: added, Deleted: 1}}}
		hub.mu.Lock()
		hub.review = &rev
		hub.mu.Unlock()
		triggerDoneCheck(t, svc, arTodoID)
		var ar map[string]any
		waitAutoReview(t, hub, "the reviewer of "+head, func() bool {
			ar, _ = st.persistedAutoReview(arTodoID)
			return ar["id"] != prev && ar["session_id"] != nil
		})
		wantReviewedChange(t, ar, rev)
		sid := ar["session_id"].(string)
		hub.mu.Lock()
		hub.transcript[sid] = []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: findings}}
		hub.mu.Unlock()
		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: sid})
		waitAutoReview(t, hub, state+" review", func() bool {
			ar, _ = st.persistedAutoReview(arTodoID)
			return ar["state"] == state
		})
		wantReviewedChange(t, ar, rev)
		return ar
	}
	first := round(nil, "a", 1, "P0 auth.go:1 refresh race\n<review-findings count=\"1\" blocking=\"1\"/>", "blocking")
	waitAutoReview(t, hub, "the rework sent", func() bool { return len(hub.snapshotSends()) > 0 })
	svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: arWorkerSess})
	round(first["id"], "b", 7, "LGTM\n<review-findings count=\"0\" blocking=\"0\"/>", "clean")
}

// The computer refuses to copy a repository without a commit, so no reviewer starts; the failed run keeps the scope it
// had collected, without a HEAD.
func TestAutoReviewBeforeTheFirstCommitKeepsTheScope(t *testing.T) {
	svc, st, hub := newChangeRecordEnv(t)
	rev := proto.GitReview{Root: arWorktree, Scope: proto.ReviewUncommitted, Base: proto.GitReviewBase{Empty: true},
		Files: []proto.GitReviewFile{{Path: "auth.go", Status: "added", Added: 2, Untracked: true}}}
	hub.review, hub.snapshotErr = &rev, &rpc.Error{Code: "no_commit", Message: "the repository has no commit yet"}
	triggerDoneCheck(t, svc, arTodoID)
	var ar map[string]any
	waitAutoReview(t, hub, "the failed review", func() bool {
		ar, _ = st.persistedAutoReview(arTodoID)
		return ar["state"] == "failed"
	})
	wantReviewedChange(t, ar, rev)
	if why, _ := ar["error"].(string); !strings.Contains(why, "no commit yet") {
		t.Errorf("error = %q, want the refused copy", why)
	}
	if _, linked := ar["session_id"]; linked || len(hub.snapshotStarts()) != 0 {
		t.Errorf("a reviewer started: run %+v, starts %v", ar, hub.snapshotStarts())
	}
}

// A folder outside Git has no change to record: the run is skipped with none of the fields.
func TestAutoReviewOutsideGitRecordsNoChange(t *testing.T) {
	svc, st, hub := newChangeRecordEnv(t)
	hub.reviewErr = &rpc.Error{Code: proto.CodeNotGit, Message: "not a Git repository"}
	triggerDoneCheck(t, svc, arTodoID)
	var ar map[string]any
	waitAutoReview(t, hub, "the skipped review", func() bool {
		ar, _ = st.persistedAutoReview(arTodoID)
		return ar["ended_at"] != nil
	})
	if ar["state"] != "skipped" || ar["error"] != nil {
		t.Errorf("run outside Git = %+v", ar)
	}
	for _, key := range []string{"head_sha", "diff_digest", "diff_files", "diff_added", "diff_deleted"} {
		if v, ok := ar[key]; ok {
			t.Errorf("%s = %v recorded without a repository", key, v)
		}
	}
}
