package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type failedQueue struct {
	*expectedQueue
	failAt string
	failed bool
	path   string
}

func failureQueue(ids ...string) *failedQueue {
	q := &failedQueue{expectedQueue: &expectedQueue{}}
	for _, id := range ids {
		q.queue = append(q.queue, NewW122QueueItem(id, id, nil, false, nil))
	}
	return q
}

func (q *failedQueue) W122WriteAgain(ctx context.Context, raw any, item W122QueueItem) error {
	if q.failed || q.failAt == item.ID() {
		q.failed = true
		return errors.New("broken pipe")
	}
	return q.expectedQueue.W122WriteAgain(ctx, raw, item)
}
func (q *failedQueue) W122JournalPath(string) string { return q.path }
func (*expectedQueue) W122JournalPath(string) string { return "" }
func (*failedQueue) W122Logf(string, ...any)         {}
func (p urgentProc) ID() string                      { return "s" }

type urgentProc struct{ expectedProc }

func (p urgentProc) ShortID() string { return "s" }
func (p urgentProc) Cancel(ctx context.Context, id string) (bool, error) {
	if id == "B" {
		return false, context.DeadlineExceeded
	}
	return p.expectedProc.Cancel(ctx, id)
}
func (p urgentProc) WriteUrgent(context.Context, any) error {
	p.q.queue = append(p.q.queue, NewW122QueueItem("U", "U", nil, true, nil))
	return nil
}
func (q *failedQueue) urgent(ctx context.Context) error {
	defer q.W122WritesTake("s")()
	return W122QueueWriteUrgent(q, ctx, urgentProc{expectedProc{q: q.expectedQueue}}, "U")
}

func TestClaudeReorderWriteFailure(t *testing.T) {
	q := failureQueue("A", "B")
	q.failAt = "B"
	_, err := W122QueueEdit(q, t.Context(), "s", []int{1, 0}, []string{"A", "B"})
	if err == nil || !strings.Contains(err.Error(), "broken pipe") || !strings.Contains(err.Error(), `["A" "B"]`) {
		t.Fatalf("queue %v, error %v, want both original IDs identified as uncertain", q.ids(), err)
	}
}

func TestClaudeUrgentRestoreFailure(t *testing.T) {
	q := failureQueue("A", "C")
	q.failAt = "A"
	err := q.urgent(t.Context())
	if err == nil || !strings.Contains(err.Error(), "urgent input accepted") || !strings.Contains(err.Error(), `["A" "C"]`) || !slices.Equal(q.ids(), []string{"U"}) {
		t.Fatalf("queue %v, error %v, want U accepted once and both originals accounted for", q.ids(), err)
	}
}

func TestClaudeUrgentCancelTimeout(t *testing.T) {
	q := failureQueue("A", "B", "C")
	err := q.urgent(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || !slices.Equal(q.ids(), []string{"A", "B", "C"}) {
		t.Fatalf("queue %v, error %v, want original order after timeout", q.ids(), err)
	}
}
