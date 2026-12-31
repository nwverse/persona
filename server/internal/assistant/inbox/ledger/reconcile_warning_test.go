package ledger

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func reconcileTestRequest(t *testing.T, id, version, action string) inboxreconcile.ParsedRequest {
	t.Helper()
	raw := map[string]any{
		"action":  action,
		"item_id": id,
		"version": version,
		"reason":  "handled",
	}
	if action == string(assistantwire.InboxReconcileDone) {
		raw["evidence_ref"] = "case-1"
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	req, err := inboxreconcile.ParseAndValidateRequest(b, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func recordVersion(it *item) string { return record.VersionOf(it) }

func owedDMItem() *item {
	now := time.Now().UTC()
	return &item{
		ID:        "dm:owed:1",
		Source:    "lark",
		Kind:      "dm",
		Tier:      "action",
		Last:      "1",
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistantwire.InboxConnector{Thread: "t1", CanReply: true},
	}
}

func closeStage(t *testing.T, b *Book, req inboxreconcile.ParsedRequest) ReconcileStage {
	t.Helper()
	return b.ReconcileStage(req, nil, false, "handled", time.Now().UTC())
}

func assertOwedWarning(t *testing.T, res assistantwire.InboxReconcileResult, want bool) {
	t.Helper()
	if want && !strings.Contains(res.Warning, "owe an external reply") {
		t.Fatalf("expected owed-reply warning, got %+v", res)
	}
	if !want && res.Warning != "" {
		t.Fatalf("unexpected warning %q", res.Warning)
	}
}

func TestReconcileRetryKeepsOwedReplyWarning(t *testing.T) {
	it := owedDMItem()
	b, _, _ := loaded(t, it)
	req := reconcileTestRequest(t, it.ID, recordVersion(it), string(assistantwire.InboxReconcileDone))

	first := closeStage(t, b, req)
	res, err := first.Result(req)
	if err != nil || !res.Changed {
		t.Fatalf("first close: changed=%v err=%v", res.Changed, err)
	}
	assertOwedWarning(t, res, true)

	// The caller lost the first response and retries: the item is already done,
	// so the idempotent result must still carry the reminder.
	retry := closeStage(t, b, req)
	retryRes, err := retry.Result(req)
	if err != nil || retryRes.Changed || !retryRes.Done {
		t.Fatalf("retry: changed=%v done=%v err=%v", retryRes.Changed, retryRes.Done, err)
	}
	assertOwedWarning(t, retryRes, true)
}

func TestReconcileConcurrentClosesBothCarryWarning(t *testing.T) {
	it := owedDMItem()
	b, _, _ := loaded(t, it)
	req := reconcileTestRequest(t, it.ID, recordVersion(it), string(assistantwire.InboxReconcileDone))

	var wg sync.WaitGroup
	results := make([]assistantwire.InboxReconcileResult, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st := b.ReconcileStage(req, nil, false, "handled", time.Now().UTC())
			results[i], errs[i] = st.Result(req)
		}(i)
	}
	wg.Wait()

	changed := 0
	for i, res := range results {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if res.Changed {
			changed++
		}
		assertOwedWarning(t, res, true)
	}
	if changed != 1 {
		t.Fatalf("expected exactly one changed closure, got %d", changed)
	}
}

func TestReconcileRetryWithoutOwedReplyHasNoWarning(t *testing.T) {
	now := time.Now().UTC()
	it := &item{
		ID:        "bot:1",
		Source:    "github",
		Kind:      "bot",
		Tier:      "action",
		Last:      "1",
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistantwire.InboxConnector{Thread: "org/repo#1", CanReply: true},
	}
	b, _, _ := loaded(t, it)
	req := reconcileTestRequest(t, it.ID, recordVersion(it), string(assistantwire.InboxReconcileDone))

	for i := 0; i < 2; i++ {
		st := closeStage(t, b, req)
		res, err := st.Result(req)
		if err != nil {
			t.Fatal(err)
		}
		assertOwedWarning(t, res, false)
	}
}

func TestReconcileUndoReopenRetriesAsNewClosureWithoutStaleWarning(t *testing.T) {
	it := owedDMItem()
	b, _, _ := loaded(t, it)
	version := recordVersion(it)
	req := reconcileTestRequest(t, it.ID, version, string(assistantwire.InboxReconcileDone))

	first := closeStage(t, b, req)
	if _, err := first.Result(req); err != nil {
		t.Fatal(err)
	}

	undo := reconcileTestRequest(t, it.ID, version, "undo")
	undoStage := b.ReconcileStage(undo, nil, false, "", time.Now().UTC())
	undoRes, err := undoStage.Result(undo)
	if err != nil || !undoRes.Changed {
		t.Fatalf("undo: changed=%v err=%v", undoRes.Changed, err)
	}
	assertOwedWarning(t, undoRes, false)

	// Reopened items take the normal close path, not the ErrAlreadyDone replay branch;
	// the warning follows the current snapshot, not the discarded closure.
	reopenReq := reconcileTestRequest(t, it.ID, version, string(assistantwire.InboxReconcileDone))
	again := closeStage(t, b, reopenReq)
	againRes, err := again.Result(reopenReq)
	if err != nil {
		t.Fatal(err)
	}
	if !againRes.Changed {
		t.Fatalf("retry after undo must be a new closure, got idempotent result: %+v", againRes)
	}
	assertOwedWarning(t, againRes, true)
}
