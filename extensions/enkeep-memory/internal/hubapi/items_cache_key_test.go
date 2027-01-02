package hubapi

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestItemsPagedCacheKeyUsesUTCSessionUpdate(t *testing.T) {
	q := ItemsQuery{Fold: true, After: 7}
	instant := time.Date(2026, 12, 23, 9, 30, 0, 123, time.UTC)
	ctxUTC := WithItemsUpdated(context.Background(), instant)
	ctxOffset := WithItemsUpdated(context.Background(), instant.In(time.FixedZone("offset", 8*3600)))
	if got, want := itemsPagedCacheKey(ctxUTC, "m/s", q), itemsPagedCacheKey(ctxOffset, "m/s", q); got != want {
		t.Fatalf("same instant produced different keys:\n%s\n%s", got, want)
	}
	later := WithItemsUpdated(context.Background(), instant.Add(time.Minute))
	if itemsPagedCacheKey(ctxUTC, "m/s", q) == itemsPagedCacheKey(later, "m/s", q) {
		t.Fatal("changed session update time must change the key")
	}
	wantZero := fmt.Sprintf("agent.items:m/s:%+v", q)
	if got := itemsPagedCacheKey(context.Background(), "m/s", q); got != wantZero {
		t.Fatalf("zero update changed original key: got %q want %q", got, wantZero)
	}
}
