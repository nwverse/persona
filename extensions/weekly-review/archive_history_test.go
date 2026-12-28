package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

type historyFixture struct {
	data         map[reviewID]reviewData
	reads        []reviewID
	indexReads   int
	revisions    []string
	readFailure  error
	indexFailure error
	modify       func(int, *reviewData)
}

func newHistory(records ...reviewData) *historyFixture {
	a := &historyFixture{data: map[reviewID]reviewData{}, revisions: []string{"a"}}
	for _, d := range records {
		a.data[d.ID] = d
	}
	return a
}

func (a *historyFixture) list(ctx context.Context) (reviewList, string, error) {
	a.indexReads++
	if a.indexFailure != nil {
		return reviewList{}, "", a.indexFailure
	}
	var index reviewList
	for _, d := range a.data {
		index.Reviews = append(index.Reviews, summaryOf(d))
	}
	return index, a.revisions[min(a.indexReads-1, len(a.revisions)-1)], ctx.Err()
}

func (a *historyFixture) review(ctx context.Context, id reviewID) (storedReview, error) {
	a.reads = append(a.reads, id)
	if a.readFailure != nil {
		return storedReview{}, a.readFailure
	}
	d := a.data[id]
	if a.modify != nil {
		a.modify(len(a.reads), &d)
	}
	return storedReview{reviewData: d, revision: fmt.Sprintf("read-%d", len(a.reads))}, ctx.Err()
}

func TestArchiveSelectsISOWeeksWithoutSkippingMissingOrFailedReviews(t *testing.T) {
	current := historyReview(friday, "en", 1, 1)
	failed := historyReview(friday.AddDate(0, 0, -7), "en", 2, 2)
	failed.State = reviewStateFailed
	oldest := historyReview(friday.AddDate(0, 0, -21), "ja", 3, 3)
	source := newHistory(current, failed, oldest)
	points, err := loadHistory(t.Context(), source, historyQuery{length: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 4 || points[0].id != oldest.ID || points[1].state != "missing" || points[2].state != "failed" ||
		points[3].id != current.ID || !slices.Equal(source.reads, []reviewID{oldest.ID, current.ID}) {
		t.Fatalf("points %+v, reads %v", points, source.reads)
	}
	if comparePoints(points[2], points[3]).alignment != unavailableWindow {
		t.Fatal("failed week was implicitly replaced")
	}
	points, err = loadHistory(t.Context(), source, historyQuery{against: oldest.ID})
	if err != nil || len(points) != 2 || points[0].id != oldest.ID || points[1].id != current.ID {
		t.Fatal(points, err)
	}
	waiting := historyReview(friday.AddDate(0, 0, 7), "en", 1, 1)
	waiting.State = reviewStatePreparing
	source.data[waiting.ID] = waiting
	points, err = loadHistory(t.Context(), source, historyQuery{length: 2})
	if err != nil || points[1].state != "preparing" || slices.Contains(source.reads, waiting.ID) {
		t.Fatal(points, err)
	}
}

func TestArchiveRejectsInvalidIndexWithoutReadingEntries(t *testing.T) {
	d := historyReview(friday, "en", 1, 1)
	q := historyQuery{length: 2}
	bad := summaryOf(d)
	bad.ID = weekID("../meeting")
	for _, lines := range [][]reviewSummary{{bad}, {summaryOf(d), summaryOf(d)}, make([]reviewSummary, keptReviews+1)} {
		if _, _, err := q.selectIDs(reviewList{Reviews: lines}); !errors.Is(err, errInvalidArchive) {
			t.Errorf("index accepted: %v", err)
		}
	}
	source := newHistory()
	if _, err := loadHistory(t.Context(), source, q); !errors.Is(err, errNoHistory) {
		t.Fatal(err)
	}
	source = newHistory(d)
	source.revisions = []string{""}
	if _, err := loadHistory(t.Context(), source, q); !errors.Is(err, errInvalidArchive) || len(source.reads) != 0 {
		t.Fatal(err)
	}
	source = newHistory(d)
	if _, err := loadHistory(t.Context(), source, historyQuery{against: d.ID}); !errors.Is(err, errBadPeriod) || len(source.reads) > 0 {
		t.Fatal(err)
	}
}

func TestArchiveRetriesAChangedSnapshotOnceAndNeverJoinsRevisions(t *testing.T) {
	d := historyReview(friday, "en", 1, 1)
	q := historyQuery{length: 2}
	a := newHistory(d)
	a.revisions = []string{"a", "b", "b", "b"}
	next := historyReview(friday, "en", 5, 6)
	next.Version = 2
	a.modify = func(n int, record *reviewData) {
		if n == 1 {
			a.data[record.ID] = next
		}
	}
	points, err := loadHistory(t.Context(), a, q)
	if err != nil || a.indexReads != 4 || len(a.reads) != 2 || points[1].version != 2 || points[1].value(stalled) != observed(6) {
		t.Fatal(points, err)
	}
	a = newHistory(d)
	a.revisions = []string{"a", "b", "c", "d"}
	if got, err := loadHistory(t.Context(), a, q); !errors.Is(err, errArchiveChanged) || got != nil || a.indexReads != 4 {
		t.Fatal(got, err)
	}
	a = newHistory(d)
	a.modify = func(_ int, record *reviewData) { record.Version++ }
	if got, err := loadHistory(t.Context(), a, q); !errors.Is(err, errInvalidArchive) || got != nil {
		t.Fatal(got, err)
	}
}

func TestArchiveFailuresDoNotReturnPartialDataOrReadAfterCancellation(t *testing.T) {
	d := historyReview(friday, "en", 1, 1)
	a := newHistory(d)
	q := historyQuery{length: 2}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := loadHistory(ctx, a, q); !errors.Is(err, context.Canceled) || got != nil || a.indexReads != 0 {
		t.Fatal(got, err)
	}
	a.readFailure = errors.New("untrusted backend diagnostic")
	if got, err := loadHistory(t.Context(), a, q); !errors.Is(err, errArchiveUnavailable) || got != nil || historyFailure(err) != "unavailable" {
		t.Fatal(got, err)
	}
	a.indexFailure = a.readFailure
	if got, err := loadHistory(t.Context(), a, q); !errors.Is(err, errArchiveUnavailable) || got != nil {
		t.Fatal(got, err)
	}
}
