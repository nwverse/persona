package book

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type removeLockProbeStore struct {
	delete func(id string) error
}

func (s *removeLockProbeStore) DeleteTodo(_ context.Context, id string) error {
	return s.delete(id)
}

// TestRemoveHoldsWritingLockThroughDeleteAndReleases proves the generic delete boundary keeps
// the writing lock while the store deletes and releases every book lock afterwards, including
// when the store refuses the deletion. Investigation parent-ledger bookkeeping no longer exists.
func TestRemoveHoldsWritingLockThroughDeleteAndReleases(t *testing.T) {
	for _, refused := range []error{nil, errors.New("refused")} {
		var b *Book
		called := false
		store := &removeLockProbeStore{delete: func(id string) error {
			called = true
			if b.writing.TryLock() {
				t.Error("DeleteTodo ran without the writing lock held")
			}
			return refused
		}}
		b = New(NewConfig(WithConfigStore(func() any { return store })))
		now := time.Now().UTC()
		b.rows = map[string]*Todo{"child": {ID: "child", DoneAt: &now, DoneBy: db.DoneByCancelled}}

		gone, err := b.Remove(context.Background(), NewRemoveRequest(
			WithRemoveRequestID("child"),
			WithRemoveRequestCurrent(func(id string) (Todo, bool) {
				row, ok := b.rows[id]
				if !ok {
					return Todo{}, false
				}
				return *row, true
			}),
		))
		if !called {
			t.Fatal("the store DeleteTodo was not called")
		}
		if !errors.Is(err, refused) {
			t.Fatalf("Remove err=%v, want %v", err, refused)
		}
		if (gone != nil) != (refused == nil) {
			t.Fatalf("gone=%v, want non-nil only on success (refused=%v)", gone, refused != nil)
		}
		if !b.writing.TryLock() {
			t.Fatal("the writing lock was retained after Remove")
		}
		if !b.mu.TryLock() {
			t.Fatal("the book mutex was retained after Remove")
		}
	}
}
