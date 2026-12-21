package driver

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

func TestReadSessionPageMergesLiveTailWhenRolloutHasOnlySessionMeta(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		threadID = "11111111-aaaa-4bbb-8ccc-222222222222"
		nodeSID  = "node-meta-only"
	)
	writeHandlerRollout(t, home, threadID, []string{metaLine(threadID)}, time.Time{})
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)

	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.log = []runtimesdk.SessionItem{
		{ID: "asst-1", Seq: 1, Kind: "text", Role: "assistant", Text: "live reply before flush"},
		{ID: "turn:t1", Seq: 2, Kind: "turn_end", Role: "system"},
	}
	d.mu.Unlock()

	page, history, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage: %v", err)
	}
	if history == "" {
		t.Fatal("expected rollout history token to be preserved")
	}
	if len(page.Items) != 2 || page.ToSeq != 2 {
		t.Fatalf("page = %d items ToSeq=%d, want 2 items ToSeq=2 (%+v)", len(page.Items), page.ToSeq, page.Items)
	}
	if page.Items[0].ID != "asst-1" || page.Items[1].ID != "turn:t1" {
		t.Fatalf("unexpected items: %+v", page.Items)
	}
}

func TestReadSessionPageMergesUnflushedLiveTailBeyondDiskRollout(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		threadID = "33333333-aaaa-4bbb-8ccc-444444444444"
		nodeSID  = "node-disk-lag"
	)
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+threadID+".jsonl")
	userLine := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"user-1","role":"user","content":[{"type":"input_text","text":"hello"}]}}` + "\n"
	if err := os.WriteFile(rolloutPath, []byte(metaLine(threadID)+"\n"+userLine), 0o644); err != nil {
		t.Fatal(err)
	}
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)

	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.log = []runtimesdk.SessionItem{
		{ID: "asst-2", Seq: 2, Kind: "text", Role: "assistant", Text: "live reply"},
		{ID: "turn:t1", Seq: 3, Kind: "turn_end", Role: "system"},
	}
	d.mu.Unlock()

	// Default backward read must include disk seq 1 plus live seq 2..3.
	page, history, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage default: %v", err)
	}
	if history == "" {
		t.Fatal("expected rollout history token")
	}
	if len(page.Items) != 3 || page.ToSeq != 3 {
		t.Fatalf("default page = %d items ToSeq=%d, want 3 items ToSeq=3 (%+v)", len(page.Items), page.ToSeq, page.Items)
	}
	if page.Items[0].ID != "user-1" || page.Items[1].ID != "asst-2" || page.Items[2].ID != "turn:t1" {
		t.Fatalf("default items = %+v", page.Items)
	}

	// Forward catch-up (after_seq=1, as used by session.watch backfill) must see seq 2..3.
	after := int64(1)
	catchUp, _, err := d.readSessionPage(nodeSID, traexstore.PageParams{AfterSeq: &after})
	if err != nil {
		t.Fatalf("readSessionPage after_seq=1: %v", err)
	}
	if len(catchUp.Items) != 2 || catchUp.ToSeq != 3 {
		t.Fatalf("after_seq=1 page = %d items ToSeq=%d, want 2 items ToSeq=3 (%+v)", len(catchUp.Items), catchUp.ToSeq, catchUp.Items)
	}
	if catchUp.Items[0].ID != "asst-2" || catchUp.Items[1].ID != "turn:t1" {
		t.Fatalf("after_seq=1 items = %+v", catchUp.Items)
	}

	// Once asst-2 flushes to disk, merging must not duplicate it while still
	// appending the not-yet-flushed turn:t1 marker.
	asstLine := `{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"asst-2","role":"assistant","content":[{"type":"output_text","text":"live reply"}]}}` + "\n"
	f, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(asstLine); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	flushed, _, err := d.readSessionPage(nodeSID, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("readSessionPage after partial flush: %v", err)
	}
	if len(flushed.Items) != 3 || flushed.ToSeq != 3 {
		t.Fatalf("flushed page = %d items ToSeq=%d, want 3 items ToSeq=3 (%+v)", len(flushed.Items), flushed.ToSeq, flushed.Items)
	}
	if flushed.Items[0].ID != "user-1" || flushed.Items[1].ID != "asst-2" || flushed.Items[2].ID != "turn:t1" {
		t.Fatalf("flushed items = %+v", flushed.Items)
	}
}
