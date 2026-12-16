package codexwake

import (
	"context"
	"testing"
	"time"
)

type memoryFenceStore struct {
	rows map[[2]string]FenceRecord
}

func (s *memoryFenceStore) PutCodexWakeFence(_ context.Context, r FenceRecord) error {
	if s.rows == nil {
		s.rows = map[[2]string]FenceRecord{}
	}
	s.rows[[2]string{r.Machine, r.Session}] = r
	return nil
}

func (s *memoryFenceStore) GetCodexWakeFence(_ context.Context, m, sid string) (FenceRecord, bool, error) {
	r, ok := s.rows[[2]string{m, sid}]
	return r, ok, nil
}

func (s *memoryFenceStore) DeleteCodexWakeFence(_ context.Context, m, sid string) error {
	delete(s.rows, [2]string{m, sid})
	return nil
}

func TestFenceBookMatchesNormalizesAndTTL(t *testing.T) {
	k := Key{Machine: "box", Session: "thread-1"}
	now := time.Unix(1700000000, 0)
	b := &FenceBook{}
	if err := b.Arm(context.Background(), nil, k, "wake:wait:abc", now); err != nil {
		t.Fatal(err)
	}
	ok, err := b.Fenced(context.Background(), nil, k, "wait:abc", now.Add(time.Second))
	if err != nil || !ok {
		t.Fatalf("fence = %v, %v", ok, err)
	}
	ok, _ = b.Fenced(context.Background(), nil, k, "wait:other", now)
	if ok {
		t.Fatal("different generation must not be fenced")
	}
	ok, _ = b.Fenced(context.Background(), nil, k, "wait:abc", now.Add(FenceTTL+time.Second))
	if ok {
		t.Fatal("expired fence must not block")
	}
	// Re-arm within TTL so Clear has a live fence to remove.
	if err := b.Arm(context.Background(), nil, k, "wake:wait:abc", now); err != nil {
		t.Fatal(err)
	}
	if cleared, _ := b.Clear(context.Background(), nil, k); !cleared {
		t.Fatal("clear should report presence")
	}
}

// TestFenceBookSurvivesRestartAcrossStore proves the durable fence is reloaded by a fresh book:
// the hot-deploy restart loses every in-memory map but the Postgres row remains (#33849).
func TestFenceBookSurvivesRestartAcrossStore(t *testing.T) {
	ctx := context.Background()
	store := &memoryFenceStore{}
	k := Key{Machine: "box", Session: "thread-1"}
	now := time.Unix(1700000000, 0)
	first := &FenceBook{}
	if err := first.Arm(ctx, store, k, "wake:park:1", now); err != nil {
		t.Fatal(err)
	}

	restarted := &FenceBook{}
	ok, err := restarted.Fenced(ctx, store, k, "park:1", now.Add(30*time.Second))
	if err != nil || !ok {
		t.Fatalf("after restart fence = %v, %v; want blocked", ok, err)
	}
	// A late pause for a genuinely new wait generation is still sent.
	ok, _ = restarted.Fenced(ctx, store, k, "park:2", now.Add(30*time.Second))
	if ok {
		t.Fatal("new wait generation must not be fenced by the old episode")
	}
	if _, err := restarted.Clear(ctx, store, k); err != nil {
		t.Fatal(err)
	}
	fresh := &FenceBook{}
	ok, _ = fresh.Fenced(ctx, store, k, "park:1", now.Add(time.Minute))
	if ok {
		t.Fatal("cleared durable fence must not survive")
	}
}

func TestFenceBaseGeneration(t *testing.T) {
	cases := map[string]string{
		"wait:abc":             "wait:abc",
		"wake:wait:abc":        "wait:abc",
		"wake:park:t":          "park:t",
		"wake:wait:abc:retry2": "wait:abc",
		"wait:abc:retry3":      "wait:abc",
		"wake:wait:abc:retry":  "wait:abc:retry",
		"wake:wait:abc:retryX": "wait:abc:retryX",
	}
	for in, want := range cases {
		if got := FenceBaseGeneration(in); got != want {
			t.Errorf("FenceBaseGeneration(%q) = %q, want %q", in, got, want)
		}
	}
}
