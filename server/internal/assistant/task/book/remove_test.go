package book

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type abandonmentFacts struct{ decision db.TodoDecisionRow }

func (abandonmentFacts) DeletedAbandonmentParents(string) []string { return []string{"b", "a", "b"} }
func (f abandonmentFacts) DeletedAbandonmentDecisions(context.Context, string) ([]db.TodoDecisionRow, error) {
	return []db.TodoDecisionRow{f.decision}, nil
}
func (abandonmentFacts) DeletedAbandonmentAllowed(Todo, Todo, RecordedFinding) bool { return false }

type removeProbe func() error

func (p removeProbe) DeleteTodo(context.Context, string) error { return p() }

// A removal hands its caller every parent ledger it wrote, the ones it took back as well, and holds no lock by then.
func TestRemoveReturnsParentLedgersAfterItsLocks(t *testing.T) {
	now := time.Now().UTC()
	decision := db.TodoDecisionRow{ID: "d1", TodoID: "child", Source: db.DecisionCard, CreatedAt: now}
	for _, refused := range []error{nil, errors.New("refused")} {
		var b *Book
		deleting := false
		b = New(NewConfig(WithConfigStore(func() any {
			return removeProbe(func() error {
				deleting = true
				if b.writing.TryLock() || b.reviewWriting.TryLock() {
					t.Error("the delete ran without both writers")
				}
				if b.rows["a"].Supervision.Investigation.Items[0].DeletedAbandonments["child"] != "d1" {
					t.Error("the delete ran before the parents were marked")
				}
				return refused
			})
		})))
		b.rows = map[string]*Todo{"child": {ID: "child", DoneAt: &now, DoneBy: db.DoneByCancelled}}
		for _, id := range []string{"a", "b"} {
			b.rows[id] = &Todo{ID: id, Supervision: &Supervision{Supervisor: "lead", Investigation: &InvestigationFindings{Version: 1, Items: []RecordedFinding{{
				ReportedAt: now.Add(-time.Hour), Disposition: FindingDisposition{FollowUp: "child"}, OwnerAbandonments: map[string]db.TodoDecisionRow{"child": decision}}}}}}
		}
		gone, parents, err := b.Remove(t.Context(), NewRemoveRequest(WithRemoveRequestID("child"), WithRemoveRequestCurrent(b.Now),
			WithRemoveRequestHasFindings(func(Todo) bool { return true }), WithRemoveRequestAbandonments(abandonmentFacts{decision}, nil, false)))
		if !deleting || !errors.Is(err, refused) || (gone != nil) != (refused == nil) {
			t.Fatalf("deleting=%v gone=%v err=%v, want the store's answer %v", deleting, gone, err, refused)
		}
		if !b.writing.TryLock() || !b.reviewWriting.TryLock() || !b.mu.TryLock() {
			t.Fatal("the removal kept a lock")
		}
		want, mark := "ab", "d1"
		if refused != nil {
			want, mark = "abab", ""
		}
		got := ""
		for _, p := range parents {
			if !p.Result().Applied() {
				t.Errorf("parent %s has no written ledger", p.TodoID())
			}
			got += p.TodoID()
		}
		if got != want || b.rows["a"].Supervision.Investigation.Items[0].DeletedAbandonments["child"] != mark ||
			b.rows["b"].Supervision.Investigation.Items[0].DeletedAbandonments["child"] != mark {
			t.Fatalf("refused=%v: parents %q, want %q with mark %q", refused, got, want, mark)
		}
	}
}
