package kb

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

func TestCandidateScanResumesAfterEverySyntheticDeadline(t *testing.T) {
	for _, kind := range []string{KindChat, KindProject} {
		t.Run(kind, func(t *testing.T) {
			e := testEngine(t, nil)
			for i := 0; i < 4; i++ {
				id := fmt.Sprintf("item-%d", i)
				var err error
				if kind == KindChat {
					err = e.Store.PutChat(&Chat{ID: id})
				} else {
					err = e.Store.PutProject(&Project{Slug: id, Name: id, Status: "active"})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			lock := heavydisk.New(filepath.Join(e.Store.Dir, heavydisk.FileName))
			admission, err := lock.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx := heavydisk.WithPhases(t.Context(), admission)
			var cursor candidateCursor
			var seen []string
			for range 4 {
				page, ids, err := scanCandidatePage(ctx, e.Store, kind, &cursor, func(scan context.Context, id string) (*string, bool, error) {
					if !heavydisk.SessionFrom(scan).Held() {
						t.Fatal("candidate read bypassed disk phase")
					}
					return &id, true, context.DeadlineExceeded
				})
				if !errors.Is(err, heavydisk.ErrPhase) || !errors.Is(err, context.DeadlineExceeded) || len(page) != 1 || len(ids) != 4 || !usableCandidatePage(ctx, err, len(page)) {
					t.Fatalf("partial page=%v ids=%v error=%v", page, ids, err)
				}
				seen = append(seen, *page[0])
				// Processing is outside the phase, even when its scan timed out.
				h, err := heavydisk.New(lock.Path()).Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				h.End()
			}
			if !slices.Equal(seen, []string{"item-0", "item-1", "item-2", "item-3"}) {
				t.Fatalf("tail starved: %v", seen)
			}
			_, _, err = scanCandidatePage(ctx, e.Store, kind, &cursor, func(context.Context, string) (*string, bool, error) {
				t.Fatal("completed cursor unexpectedly reread prefix")
				return nil, false, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if cursor.started {
				t.Fatal("cycle did not finish")
			}
			parent, cancel := context.WithCancel(ctx)
			cancel()
			if usableCandidatePage(parent, errors.Join(heavydisk.ErrPhase, context.DeadlineExceeded), 1) {
				t.Fatal("canceled caller accepted partial candidates")
			}
		})
	}
}

func TestCandidateScanCancellationDoesNotPoisonNextCycle(t *testing.T) {
	e := testEngine(t, nil)
	if err := e.Store.PutChat(&Chat{ID: "one"}); err != nil {
		t.Fatal(err)
	}
	var cursor candidateCursor
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := scanCandidatePage(ctx, e.Store, KindChat, &cursor, func(context.Context, string) (*Chat, bool, error) {
		t.Fatal("canceled scan read metadata")
		return nil, false, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	page, _, err := scanCandidatePage(t.Context(), e.Store, KindChat, &cursor, func(_ context.Context, id string) (*Chat, bool, error) { c, ok := e.Store.Chat(id); return c, ok, nil })
	if err != nil || len(page) != 1 {
		t.Fatalf("next cycle failed: %v %v", page, err)
	}
}

func TestCandidateCursorBoundedSeededPageProgress(t *testing.T) {
	for seed := int64(0); seed < 16; seed++ {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			e := testEngine(t, nil)
			var expected []string
			for i := 0; i < 8; i++ {
				id := fmt.Sprintf("record-%d", i)
				expected = append(expected, id)
				if err := e.Store.PutChat(&Chat{ID: id}); err != nil {
					t.Fatal(err)
				}
			}
			var cursor candidateCursor
			rng := rand.New(rand.NewSource(seed))
			var got []string
			for step := 0; step < 16; step++ {
				budget := 1 + rng.Intn(3)
				reads := 0
				page, _, err := scanCandidatePage(t.Context(), e.Store, KindChat, &cursor, func(_ context.Context, id string) (*string, bool, error) {
					reads++
					if reads == budget {
						return &id, true, context.DeadlineExceeded
					}
					return &id, true, nil
				})
				if err != nil && !errors.Is(err, heavydisk.ErrPhase) {
					t.Fatalf("seed=%d step=%d: %v", seed, step, err)
				}
				for _, id := range page {
					got = append(got, *id)
				}
				if err == nil {
					break
				}
			}
			if !slices.Equal(got, expected) || cursor.started {
				t.Fatalf("seed=%d: progress=%v expected=%v unfinished=%v", seed, got, expected, cursor.started)
			}
		})
	}
}
