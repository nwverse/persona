package relayrows

import (
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
)

func TestUnlockedOverlappingFailuresPreserveWholeStateRetry(t *testing.T) {
	const conv = "conv-a"
	ctx := t.Context()
	st := newFakeStore()
	base := testMsg{Text: "base"}
	first := testMsg{Text: "first"}
	second := testMsg{Text: "second"}
	external := testMsg{Text: "external"}
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{conv: {base}}})
	persisted := cloneTestDoc(live)
	loaded := true
	var mu sync.Mutex

	entered := make(chan struct{})
	release := make(chan struct{})
	rolledBack := make(chan struct{})
	calls := 0
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		calls++
		if calls == 1 {
			close(entered)
			<-release
		} else {
			// The second rollback must be last, regardless of stripe lock scheduling.
			<-rolledBack
		}
		return true, 0, false, io.ErrUnexpectedEOF
	}
	var firstErr error
	go func() {
		mu.Lock()
		defer mu.Unlock()
		live.Queue[conv] = append(live.Queue[conv], first)
		firstErr = book.Unlocked(ctx, &mu, &live, &persisted, &loaded, conv)
		close(rolledBack)
	}()

	select {
	case <-entered:
	case <-rolledBack:
		t.Fatalf("first write returned before reaching the store: %v", firstErr)
	}
	mu.Lock()
	// Holding mu keeps the first registration alive until the second write joins it.
	close(release)
	live.Queue[conv] = append(live.Queue[conv], second)
	secondErr := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, conv)
	mu.Unlock()
	<-rolledBack
	if calls != 2 || !errors.Is(firstErr, io.ErrUnexpectedEOF) || !errors.Is(secondErr, io.ErrUnexpectedEOF) {
		t.Fatalf("got %d compares and errors (%v, %v), want two transient failures", calls, firstErr, secondErr)
	}
	if got := persisted.Queue[conv]; !slices.Equal(got, []testMsg{base}) {
		t.Errorf("rollback included an unsaved message: %v", got)
	}

	// Retry the whole document against a row another writer has advanced.
	st.onCompare = nil
	st.putDirect("assistant.relay.conv:"+conv, map[string]any{"queue": []testMsg{base, external}})
	var fresh testDoc
	rev, _, err := book.SettingWithRevision(ctx, "assistant.relay", &fresh)
	if err != nil {
		t.Fatal(err)
	}
	merged := mergeTestDocDelta(persisted, live, fresh)
	if _, saved, err := book.CompareSettingRevision(ctx, "assistant.relay", rev, merged); err != nil || !saved {
		t.Fatalf("whole-state retry: saved=%v err=%v", saved, err)
	}
	var stored testDoc
	if _, _, err := book.SettingWithRevision(ctx, "assistant.relay", &stored); err != nil {
		t.Fatal(err)
	}
	if got, want := stored.Queue[conv], []testMsg{base, external, first, second}; !slices.Equal(got, want) {
		t.Fatalf("stored queue after retry = %v, want %v", got, want)
	}
}

func TestAdmitUnlockedReleasesInFlightOnFollowUpPanic(t *testing.T) {
	const conv = "conv-a"
	st := newFakeStore()
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{conv: {{Text: "base"}}}})
	persisted := cloneTestDoc(live)
	loaded := true
	var mu sync.Mutex

	failure := errors.New("follow-up panic")
	calls := 0
	st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
		calls++
		if calls == 1 {
			rev, saved, err := st.compare(key, expected, value)
			book.Invalidate()
			return true, rev, saved, err
		}
		mu.Lock()
		defer mu.Unlock()
		if f := book.flying[conv]; f == nil || f.count != 1 {
			t.Fatalf("missing follow-up registration: %+v", f)
		}
		panic(failure)
	}

	mu.Lock()
	defer func() {
		if got := recover(); got != failure {
			t.Errorf("panic = %v, want %v", got, failure)
		}
		if mu.TryLock() {
			t.Error("caller lock was not restored")
		}
		defer mu.Unlock()
		if f := book.flying[conv]; f != nil {
			t.Errorf("follow-up registration leaked: %+v", f)
		}
	}()
	_ = AdmitUnlocked(t.Context(), book, &mu, &live, &persisted, &loaded, conv, true, cloneTestDoc,
		func(cand *testDoc) { cand.Queue[conv] = append(cand.Queue[conv], testMsg{Text: "admitted"}) },
		mergeTestDocDelta, nil, nil)
}

func TestCommitScopedUnlockedPanicReleasesOnlyItsOwnReferences(t *testing.T) {
	const conv = "conv-a"
	st := newFakeStore()
	book, live := openBenchBook(t, st, benchHeadDoc{
		Queue:            map[string][]testMsg{conv: {{Text: "base"}}},
		SupervisePending: map[string]testMsg{"pending": {Text: "pending"}},
	})
	persisted := CloneState(live)
	loaded := true
	var mu sync.Mutex

	// Another writer already owns one reference to each scope.
	row, head := &inFlight{count: 1}, &inFlight{count: 1}
	book.flying = map[string]*inFlight{conv: row}
	book.flyingHead = head
	failure := errors.New("scoped follow-up panic")
	calls := 0
	book.store = &observingStore{fakeStore: st, onMulti: func(map[string]int64, map[string]any) {
		calls++
		if calls == 1 {
			book.Invalidate()
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if row.count != 2 || head.count != 2 {
			t.Fatalf("follow-up did not register both scopes: row=%d head=%d", row.count, head.count)
		}
		panic(failure)
	}}

	mu.Lock()
	defer mu.Unlock()
	defer func() {
		if got := recover(); got != failure {
			t.Fatalf("panic = %v, want %v", got, failure)
		}
		if book.flying[conv] != row || row.count != 1 || book.flyingHead != head || head.count != 1 {
			t.Errorf("expected only the original references, got row=%+v head=%+v", book.flying[conv], book.flyingHead)
		}
	}()
	_, _ = CommitScopedUnlocked(t.Context(), book, &mu, &live, &persisted, &loaded, conv, true, true,
		func(cand *benchHeadDoc) bool {
			cand.Queue[conv] = append(cand.Queue[conv], testMsg{Text: "admitted"})
			delete(cand.SupervisePending, "pending")
			return true
		}, mergeBenchDocDelta, nil, nil)
}
