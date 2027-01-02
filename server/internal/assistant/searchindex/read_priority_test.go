package searchindex

import (
	"context"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestSearchFetchMarksBackgroundAndBackfillRead(t *testing.T) {
	base := platformtest.NewBase(t)
	var mu sync.Mutex
	var calls int
	var sawBG, sawBackfill bool
	base.HandleCalls(func(ctx context.Context, _ string, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionItems {
			mu.Lock()
			calls++
			sawBG = IsBackgroundCall(ctx)
			sawBackfill = devicewire.IsBackfillRead(ctx)
			mu.Unlock()
		}
		return map[string]any{"history": "h1", "items": []any{}}, nil
	})

	c := newTestComponent(&fakeHost{FakeBase: base})
	if _, err := c.searchFetch(t.Context(), "server", "chat-1", 0); err != nil {
		t.Fatalf("searchFetch: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 session.items call, got %d", calls)
	}
	if !sawBG {
		t.Fatal("searchFetch did not mark context with searchindex.WithBackgroundCall")
	}
	if !sawBackfill {
		t.Fatal("searchFetch did not mark context with devicewire.WithBackfillRead")
	}
}

func TestIsBackgroundCallRecognizesExplicitBackfillRead(t *testing.T) {
	if IsBackgroundCall(nil) {
		t.Fatal("nil context must not be background")
	}
	if IsBackgroundCall(context.Background()) {
		t.Fatal("plain context must not be background")
	}
	if !IsBackgroundCall(WithBackgroundCall(context.Background())) {
		t.Fatal("WithBackgroundCall must be background")
	}
	if !IsBackgroundCall(devicewire.WithBackfillRead(context.Background())) {
		t.Fatal("devicewire.WithBackfillRead must be recognized by IsBackgroundCall")
	}
}
