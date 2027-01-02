package background

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// forkStore is the persisted fork table for the RegisterFork tests. The first read can be made to fail; writes count
// through PutSetting so a test can prove the caller never persists a residual table.
type forkStore struct {
	mu       sync.Mutex
	tables   map[string][]byte
	failRead bool
	puts     int
}

func newForkStore() *forkStore {
	return &forkStore{tables: map[string][]byte{}}
}

func (s *forkStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failRead {
		return false, errors.New("setting read rejected")
	}
	raw, ok := s.tables[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (s *forkStore) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tables[key] = raw
	s.puts++
	return nil
}

func (s *forkStore) forkIDs(t *testing.T) map[string]Fork {
	t.Helper()
	var got map[string]Fork
	if _, err := s.Setting(context.Background(), ForksKey, &got); err != nil {
		t.Fatalf("read persisted forks: %v", err)
	}
	return got
}

// A failed first read must keep the new registration in memory but hand back no writable snapshot, so the residual
// table never overwrites the persisted one. The next successful read merges the stored branch and the in-memory one.
func TestFailedForkLoadKeepsExistingBranches(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	st := newForkStore()
	first := map[string]Fork{"jia": {base: "base", machine: "m1", at: now}}
	if err := st.PutSetting(ctx, ForksKey, first); err != nil {
		t.Fatalf("seed forks: %v", err)
	}

	b := &Book{}
	st.failRead = true
	snapshot, ok := b.RegisterFork(ctx, st, nil, "yi", "base", "m2", now.Add(time.Second))
	if ok || snapshot != nil {
		t.Fatalf("partial fork snapshot escaped: ok=%v snapshot=%+v", ok, snapshot)
	}
	if st.puts != 1 {
		// The seed write is the only PutSetting before the failed registration; the product path must not write.
		t.Fatalf("failed load must not trigger a fork write, puts=%d", st.puts)
	}
	if got := b.rounds.forks["yi"]; got.base != "base" || got.machine != "m2" {
		t.Fatalf("the registration must stay in memory despite the failed load: %+v", got)
	}

	st.failRead = false
	snapshot, ok = b.RegisterFork(ctx, st, nil, "bing", "base", "m3", now.Add(2*time.Second))
	if !ok || snapshot == nil {
		t.Fatalf("after a successful load the snapshot must be writable: ok=%v snapshot=%+v", ok, snapshot)
	}
	if err := st.PutSetting(ctx, ForksKey, snapshot); err != nil {
		t.Fatalf("persist merged forks: %v", err)
	}
	persisted := st.forkIDs(t)
	for _, id := range []string{"jia", "yi", "bing"} {
		if _, ok := persisted[id]; !ok {
			t.Fatalf("persisted table missing %q: %+v", id, persisted)
		}
	}

	// A fresh book reading the persisted table sees all three branches.
	restored := &Book{}
	if _, ok := restored.RegisterFork(ctx, st, nil, "ding", "base", "m4", now.Add(3*time.Second)); !ok {
		t.Fatal("restored book should load and return a writable snapshot")
	}
	got := restored.ForksForBase(ctx, st, nil, "base")
	for _, id := range []string{"jia", "yi", "bing", "ding"} {
		if _, ok := got[id]; !ok {
			t.Fatalf("restored book missing fork %q: %+v", id, got)
		}
	}
}
