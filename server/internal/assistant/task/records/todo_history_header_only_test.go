package records

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestTodoHistoryHeaderOnlySkipsTodoDetailsByID(t *testing.T) {
	var mu sync.RWMutex
	store := &todoDetailStore{}
	h := newHistory(store)
	for i := range 200 {
		h.Index(fmt.Sprintf("cold_%03d", i), time.Time{})
	}
	mu.RLock()
	defer mu.RUnlock()

	batch, err := h.BatchLocked(WithHeaderOnly(t.Context()), &mu, nil, nil)
	if err != nil {
		t.Fatalf("header-only batch: %v", err)
	}
	if batch != nil || store.calls != 0 {
		t.Fatalf("header-only read called TodoDetailsByID %d times (batch=%v), want 0", store.calls, batch)
	}

	// Non-header-only reads (e.g. search ?q= or legacy /todos) still hydrate from TodoDetailsByID.
	full, err := h.BatchLocked(t.Context(), &mu, map[string]bool{"cold_000": true}, nil)
	if err != nil {
		t.Fatalf("full batch: %v", err)
	}
	if store.calls != 1 || full["cold_000"] == nil || full["cold_000"].notes != "full cold_000" {
		t.Fatalf("full read did not hydrate cold detail: calls=%d got=%+v", store.calls, full["cold_000"])
	}
}
