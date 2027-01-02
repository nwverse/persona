package supervisequeue

import (
	"context"
	"testing"
	"time"
)

type memoryReportStore struct {
	values map[string]any
}

func (m *memoryReportStore) Setting(_ context.Context, key string, out any) (bool, error) {
	v, ok := m.values[key]
	if !ok {
		return false, nil
	}
	if ptr, ok := out.(*string); ok {
		*ptr = v.(string)
	}
	if ptr, ok := out.(*bool); ok {
		*ptr, _ = v.(bool)
	}
	return true, nil
}

func (m *memoryReportStore) PutSetting(_ context.Context, key string, value any) error {
	m.values[key] = value
	return nil
}

// TestBeginReportReplayKeepsOneReceipt proves a replayed report_id returns the committed
// answer without a second finish, so report effects are applied once.
func TestBeginReportReplayKeepsOneReceipt(t *testing.T) {
	ctx := context.Background()
	store := &memoryReportStore{values: map[string]any{}}
	at := time.Now().UTC()
	linked := at.Add(-time.Hour)
	const id = "11111111-1111-4111-8111-111111111111"

	key, previous, finish, err := BeginReport(ctx, store, "todo-1", "box", "worker", id, "", at, linked)
	if err != nil || previous != "" || finish == nil {
		t.Fatalf("first report: key=%q previous=%q finish=%v err=%v", key, previous, finish != nil, err)
	}
	answer := "recorded once"
	var reportErr error
	finish(&answer, &reportErr)
	if reportErr != nil {
		t.Fatal(reportErr)
	}

	key2, previous2, finish2, err := BeginReport(ctx, store, "todo-1", "box", "worker", id, "", at.Add(time.Second), linked)
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if key2 != key || previous2 != answer || finish2 != nil {
		t.Fatalf("replay: key=%q previous=%q finish=%v, want same key, stored answer and nil finish", key2, previous2, finish2 != nil)
	}

	// A different report id is a new receipt.
	_, previous3, finish3, err := BeginReport(ctx, store, "todo-1", "box", "worker", "22222222-2222-4222-8222-222222222222", "", at, linked)
	if err != nil || previous3 != "" || finish3 == nil {
		t.Fatalf("new report: previous=%q finish=%v err=%v", previous3, finish3 != nil, err)
	}
}

// TestNotifyReportRejectionRunsOnce proves a replayed rejected report notifies the supervisor
// once even when the same report receipt is handled again.
func TestNotifyReportRejectionRunsOnce(t *testing.T) {
	ctx := context.Background()
	store := &memoryReportStore{values: map[string]any{}}
	calls := 0
	notify := func() error { calls++; return nil }
	key := "assistant.worker_report.todo-1.box.worker.11111111-1111-4111-8111-111111111111"
	if err := NotifyReportRejection(ctx, store, key, notify); err != nil {
		t.Fatal(err)
	}
	if err := NotifyReportRejection(ctx, store, key, notify); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("rejection notices = %d, want 1", calls)
	}
}
