package memoryhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// A caller-owned deadline (the handoff budget) must not count as a source
// failure: otherwise one short-budget scene trips the shared breaker for the
// main conversation and workers.
func TestFinishReadCallerDeadlineDoesNotCountFailure(t *testing.T) {
	tr := &Tracker{}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	st := tr.sourceState(key, &testRuntime{id: "qa-memory"}, 1, 1)
	lease := memoryReadLease{state: st, ctx: st.lifetime, order: 1}

	tr.finishRead(lease, MemorySourceRead{Err: context.DeadlineExceeded}, false, true, context.DeadlineExceeded)
	tr.mu.Lock()
	failures := st.failures
	retryAt := st.retryAt
	tr.mu.Unlock()
	if failures != 0 || !retryAt.IsZero() {
		t.Fatalf("caller deadline counted as failure: failures=%d retryAt=%v", failures, retryAt)
	}

	// A real connection/protocol error still counts and opens the breaker after
	// the same threshold.
	lease.order = 2
	tr.finishRead(lease, MemorySourceRead{Err: errors.New("connection reset")}, false, true, nil)
	lease.order = 3
	tr.finishRead(lease, MemorySourceRead{Err: errors.New("bad protocol")}, false, true, nil)
	tr.mu.Lock()
	failures = st.failures
	retryAt = st.retryAt
	tr.mu.Unlock()
	if failures != memoryFailuresBeforeBackoff || retryAt.IsZero() {
		t.Fatalf("real failures not counted: failures=%d retryAt=%v", failures, retryAt)
	}
}

// Deadline from the shared source lifetime (for example a settings fence) is
// also not a source failure: it is cancellation, not an answer.
func TestFinishReadSourceCancelDoesNotCountFailure(t *testing.T) {
	tr := &Tracker{}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	st := tr.sourceState(key, &testRuntime{id: "qa-memory"}, 1, 1)
	lease := memoryReadLease{state: st, ctx: st.lifetime, order: 1}

	tr.finishRead(lease, MemorySourceRead{Err: context.Canceled}, false, true, context.Canceled)
	tr.mu.Lock()
	failures := st.failures
	tr.mu.Unlock()
	if failures != 0 {
		t.Fatalf("cancellation counted as failure: %d", failures)
	}
}

// A backoff skip must be visible in logs with extension/contribution only,
// never the query, entry text or provider error body.
func TestMemoryReadsBackoffSkipLogsReasonWithoutContent(t *testing.T) {
	h := testService(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	h.sources.tracker.now = func() time.Time { return now }

	var logMu sync.Mutex
	var logs []string
	h.sources.logf = func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}

	const secret = "super-secret-memory-body-xyz"
	calls := 0
	h.sources.tracker.openCaller = func(string) Caller {
		return hookMemoryCaller{call: func(_ context.Context, _ string, _ any, _ any) error {
			calls++
			return errors.New("connection refused " + secret)
		}}
	}

	bounds := memoryTestBounds()
	for i := 0; i < memoryFailuresBeforeBackoff; i++ {
		reads := h.MemorySourceReads(context.Background(), bounds)
		if len(reads) != 1 || reads[0].Err == nil {
			t.Fatalf("pull %d failed: %+v", i, reads)
		}
	}
	if calls != memoryFailuresBeforeBackoff {
		t.Fatalf("provider calls=%d, want %d", calls, memoryFailuresBeforeBackoff)
	}

	logMu.Lock()
	logs = nil
	logMu.Unlock()

	reads := h.MemorySourceReads(context.Background(), bounds)
	if len(reads) != 1 || !errors.Is(reads[0].Err, ErrSourceBackoff) {
		t.Fatalf("want ErrSourceBackoff, got %+v", reads)
	}

	logMu.Lock()
	defer logMu.Unlock()
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "backing off") || !strings.Contains(joined, "qa-memory") || !strings.Contains(joined, "memory") {
		t.Fatalf("backoff skip not logged with reason: %q", joined)
	}
	if strings.Contains(joined, secret) || strings.Contains(joined, "connection refused") {
		t.Fatalf("backoff log leaked provider error body: %q", joined)
	}
}
