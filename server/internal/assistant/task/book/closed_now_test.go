package book

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ClosedForGoodNow answers what Now(id).ClosedForGood() answers, for every kind of row a list holds, without a copy
// (#53238): a list build asks it for every row.
func TestClosedForGoodNowMatchesNow(t *testing.T) {
	done := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	b := New(Config{})
	b.rows = map[string]*Todo{
		"open":      {ID: "open"},
		"done":      {ID: "done", DoneAt: &done},
		"failed":    {ID: "failed", DoneAt: &done, StartError: "no launcher"},
		"cancelled": {ID: "cancelled", DoneAt: &done, StartError: "no launcher", DoneBy: db.DoneByCancelled},
		"reviewed":  {ID: "reviewed", DoneAt: &done, Supervision: &Supervision{State: ReviewAccepted}},
	}
	for _, id := range []string{"open", "done", "failed", "cancelled", "reviewed", "gone"} {
		live, wantOK := b.Now(id)
		closed, ok := b.ClosedForGoodNow(id)
		if ok != wantOK || ok && closed != live.ClosedForGood() {
			t.Errorf("%s: ClosedForGoodNow = (%v, %v), want (%v, %v)", id, closed, ok, live.ClosedForGood(), wantOK)
		}
	}
	// A list projection may not change the book's rows: the answer reads them, it does not keep them.
	rows, err := b.ListedRows(context.Background(), nil, nil)
	if err != nil || len(rows) != len(b.rows) {
		t.Fatalf("ListedRows = %d rows (%v), want %d", len(rows), err, len(b.rows))
	}
	kept, err := b.ListedRows(context.Background(), nil, func(t Todo) bool { return t.DoneAt == nil })
	if err != nil || len(kept) != 1 || kept[0].Todo().ID != "open" {
		t.Fatalf("ListedRows with keep = %d rows (%v), want only open", len(kept), err)
	}
	for _, row := range rows {
		if got := row.Todo(); got.Supervision != nil {
			got.Supervision.State = "changed" // a deep copy: the book's supervision stays as it was
			if b.rows[got.ID].Supervision.State == "changed" {
				t.Fatalf("%s: a listed row shares the book's supervision", got.ID)
			}
		}
	}
}
