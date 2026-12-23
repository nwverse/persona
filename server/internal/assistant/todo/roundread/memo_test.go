package roundread

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDoSharesValueAndErrorWithinRound(t *testing.T) {
	ctx := With(t.Context())
	var calls atomic.Int32
	fetch := func() (map[string]int, error) {
		calls.Add(1)
		return map[string]int{"a": 1}, nil
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := Do(ctx, "queue", fetch)
			if err != nil || got["a"] != 1 {
				t.Errorf("Do = %v, %v", got, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("fetch called %d times, want 1", calls.Load())
	}
	if _, err := Do(ctx, "other", func() (int, error) { return 0, errors.New("failed") }); err == nil {
		t.Fatal("the other key did not return its error")
	}
}

func TestDoWithoutRoundDoesNotCache(t *testing.T) {
	ctx := t.Context()
	var calls int
	for range 2 {
		if _, err := Do(ctx, "queue", func() (int, error) { calls++; return calls, nil }); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 without a round", calls)
	}
}

func TestKeepAnswersWithoutAFetch(t *testing.T) {
	never := func() (*int, error) { t.Error("a kept value was fetched"); return nil, nil }
	ctx := With(t.Context())
	if Has(ctx, "a") {
		t.Error("an empty round has a value")
	}
	one, two := 1, 2
	Keep(ctx, "a", &one)
	Keep(ctx, "a", &two) // the first stays
	Keep[*int](ctx, "none", nil)
	if got, err := Do(ctx, "a", never); err != nil || got != &one || !Has(ctx, "a") {
		t.Errorf("Do = %v, %v", got, err)
	}
	if got, err := Do(ctx, "none", never); err != nil || got != nil {
		t.Errorf("Do = %v, %v; want the kept nil", got, err)
	}
	if got, _ := Do(ctx, "read", func() (*int, error) { return &one, nil }); got != &one || !Has(ctx, "read") {
		t.Error("a read name is not held")
	}
	Keep(ctx, "read", &two)
	if got, _ := Do(ctx, "read", never); got != &one {
		t.Error("Keep replaced a value already read")
	}

	Keep(t.Context(), "a", &one) // no round: nothing to keep it in
	if got, _ := Do(t.Context(), "a", func() (*int, error) { return &two, nil }); got != &two || Has(t.Context(), "a") {
		t.Error("a value was kept without a round")
	}
}
