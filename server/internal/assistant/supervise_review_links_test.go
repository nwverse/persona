package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// TestReadTaskReviewArgsMergesDistinctLegacyLink guards the #33237 regression where the
// task_review entry replaced normalizedCardLinks with Strict(links) and dropped a distinct
// non-empty legacy `link` whenever structured `links` were also present.
func TestReadTaskReviewArgsMergesDistinctLegacyLink(t *testing.T) {
	raw := json.RawMessage(`{
		"todo_id": "todo_1",
		"verdict": "accepted",
		"link": "https://example.com/legacy-deliverable",
		"links": [{"label": "PR", "url": "https://github.com/org/repo/pull/12"}]
	}`)
	rc, err := readTaskReviewArgs(context.Background(), raw, false, time.Now().UTC(), false)
	if err != nil {
		t.Fatalf("readTaskReviewArgs: %v", err)
	}
	if len(rc.args.Links) != 2 {
		t.Fatalf("want structured + distinct legacy merged (2), got %+v", rc.args.Links)
	}
	urls := []string{rc.args.Links[0].URL, rc.args.Links[1].URL}
	if urls[0] != "https://github.com/org/repo/pull/12" || urls[1] != "https://example.com/legacy-deliverable" {
		t.Fatalf("unexpected merged order/urls: %v", urls)
	}
	// The legacy scalar stays populated for the materializer and TaskReview.Link.
	if rc.args.Link != "https://example.com/legacy-deliverable" {
		t.Fatalf("legacy scalar must be retained, got %q", rc.args.Link)
	}
}

func TestReadTaskReviewArgsLegacyOnlyStillValidates(t *testing.T) {
	raw := json.RawMessage(`{
		"todo_id": "todo_1",
		"verdict": "accepted",
		"link": "javascript:alert(1)"
	}`)
	if _, err := readTaskReviewArgs(context.Background(), raw, false, time.Now().UTC(), false); err == nil {
		t.Fatal("unsafe legacy-only link accepted")
	}
}
