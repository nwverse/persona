package book

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutoReviewChangeSurvivesTheLedgerRow(t *testing.T) {
	v := &Supervision{AutoReview: &AutoReview{ID: "rv_1", State: "clean", WorkerSessionID: "s1",
		HeadSHA: "0123456789abcdef0123456789abcdef01234567", DiffDigest: strings.Repeat("d", 64), DiffFiles: 3, DiffAdded: 20, DiffDeleted: 5}}
	for name, got := range map[string]*AutoReview{"row": SupervisionFromRow(v.Row("todo_x")).AutoReview, "clone": v.Clone().AutoReview} {
		if got == nil || got.HeadSHA != v.AutoReview.HeadSHA || got.DiffDigest != v.AutoReview.DiffDigest ||
			got.DiffFiles != 3 || got.DiffAdded != 20 || got.DiffDeleted != 5 || got.WorkerSessionID != "s1" {
			t.Errorf("%s: auto review = %+v, want %+v", name, got, v.AutoReview)
		}
	}
}

// A ledger stored without the change's fields reads as before, and writing it back adds none of them.
func TestAutoReviewReadsALedgerWithoutTheChange(t *testing.T) {
	stored := json.RawMessage(`{"id":"rv_old","state":"blocking","work":"w","round":1,"machine_id":"box","cwd":"/repo",
		"started_at":"2026-01-02T03:04:05Z","findings":"P1 a.go:1","count":2,"blocking":1,"worker_session_id":"s1"}`)
	v := SupervisionFromRow(db.TodoSupervisionRow{Reviews: json.RawMessage("[]"), AutoReview: stored})
	a := v.AutoReview
	if a == nil || a.ID != "rv_old" || a.State != "blocking" || a.Round != 1 || a.Count != 2 || a.Blocking != 1 || a.WorkerSessionID != "s1" {
		t.Fatalf("old ledger = %+v", a)
	}
	if a.HeadSHA != "" || a.DiffDigest != "" || a.DiffFiles != 0 || a.DiffAdded != 0 || a.DiffDeleted != 0 {
		t.Fatalf("old ledger gained a change: %+v", a)
	}
	back := v.Row("todo_x").AutoReview
	for _, key := range []string{"head_sha", "diff_digest", "diff_files", "diff_added", "diff_deleted"} {
		if strings.Contains(string(back), key) {
			t.Errorf("unknown %s was written: %s", key, back)
		}
	}
}

func TestAutoReviewRecordChange(t *testing.T) {
	others := []string{"service-b"}
	a := &AutoReview{RepoRoot: "/repo/kept"}
	a.RecordChange("", others, assistantwire.CodeReviewKey{HeadSHA: "head", DiffDigest: "digest"},
		proto.GitReview{Files: []proto.GitReviewFile{{Path: "a.go", Added: 3, Deleted: 1}, {Path: "b.go", Added: 2}}})
	others[0] = "mutated"
	if a.RepoRoot != "/repo/kept" || !slices.Equal(a.OtherRepos, []string{"service-b"}) || a.HeadSHA != "head" || a.DiffDigest != "digest" ||
		a.DiffFiles != 2 || a.DiffAdded != 5 || a.DiffDeleted != 1 {
		t.Fatalf("recorded = %+v", a)
	}
	a.RecordChange("/repo/new", nil, assistantwire.CodeReviewKey{DiffDigest: "next"}, proto.GitReview{})
	if a.RepoRoot != "/repo/new" || !slices.Equal(a.OtherRepos, []string{"service-b"}) || a.HeadSHA != "" || a.DiffDigest != "next" || a.DiffFiles != 0 {
		t.Fatalf("recorded again = %+v", a)
	}
}
