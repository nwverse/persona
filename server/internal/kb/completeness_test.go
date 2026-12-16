package kb

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestBodyEnvelope(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	it := ItemFromWire(kbwire.Item{Kind: KindDoc, Content: "café", ModifiedAt: at.Add(time.Hour), BodyFetchedAt: at})
	if it.BodyState != "complete" || it.BodyBytes != 5 || !it.Stale() || it.MetadataOnly() {
		t.Fatal(it)
	}
	it.BodySourceUpdatedAt = at
	if it.Stale() {
		t.Fatal("equal timestamps are fresh")
	}
	for _, state := range []string{"pending_sync", "truncated", "denied_permission", "restricted_l4", "unsupported_type", "no_minutes", "not_found", "too_large"} {
		it.BodyState = state
		if !it.MetadataOnly() {
			t.Fatal(state)
		}
	}
}

func TestMetadataOnlyTagAndRefill(t *testing.T) {
	m := &tagReplyModel{}
	e := testEngine(t, m)
	ctx := context.Background()
	w := kbwire.Item{Kind: KindMeeting, ID: "one", Title: "Meeting", BodyState: "pending_sync"}
	put := func() {
		t.Helper()
		if _, err := e.IngestItems(ctx, "example", []kbwire.Item{w}); err != nil {
			t.Fatal(err)
		}
	}
	put()
	if _, err := e.TagItems(ctx, 1); err != nil || m.calls != 0 {
		t.Fatal(err, m.calls)
	}
	in, _ := e.projectEvidence(&Project{Slug: "example", Items: []string{"meetings/one"}}, projectTimeline{})
	if len(in.cutoff.Sources) != 0 {
		t.Fatal(in.cutoff)
	}
	w.Content = "minutes"
	w.BodyState = ""
	put()
	w.Content = ""
	w.Title = "Renamed"
	put()
	it, ok := e.Store.Item(KindMeeting, "one")
	if !ok || it.MetadataOnly() || it.BodyBytes != 7 || it.Content != "minutes" || it.Title != "Renamed" {
		t.Fatal(it)
	}
}

func TestCanonicalBodyCompletion(t *testing.T) {
	e := testEngine(t, nil)
	w := kbwire.Item{Kind: KindMeeting, ID: "meeting", CanonicalKey: "meeting:one", Revision: 4, Title: "Agenda", BodyState: "truncated", Content: "partial"}
	collect(t, e, "example", w)
	w.BodyState = "complete"
	w.Content = "complete transcript"
	collect(t, e, "example", w)
	w.Revision = 3
	w.BodyState = "pending_sync"
	w.Content = ""
	collect(t, e, "example", w)
	it, ok := e.Store.Item(KindMeeting, w.ID)
	if !ok || it.BodyState != "complete" || it.Content != "complete transcript" || it.BodyBytes != len(it.Content) {
		t.Fatal(it)
	}
}
