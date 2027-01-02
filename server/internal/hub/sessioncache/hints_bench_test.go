package sessioncache

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// slowWriter is a bus to the manager that takes delay for every write: a backed-up connection.
type slowWriter struct{ delay time.Duration }

func (w slowWriter) Write(b []byte) (int, error) {
	<-time.After(w.delay)
	return len(b), nil
}

// BenchmarkItemsReadHint is what an items read spends telling the manager about its page's cards (#53209).
// "sync" is the handler before the fix: a notify on context.Background(), which waits for the bus write. "hint" is
// the handler now: Hints.Send encodes the event and queues it. "backed_up" gives every bus write 2ms; "healthy"
// writes at once. ns/op is the time the read is held; dropped/op is the share of hints dropped on a full queue.
//
//	go test -run '^$' -bench BenchmarkItemsReadHint ./internal/hub/sessioncache/
func BenchmarkItemsReadHint(b *testing.B) {
	params := map[string]any{"machine_id": "m1", "session_id": "s1", "history": "h1", "settled_count": 1,
		"items": []map[string]any{{"id": "a1#0", "seq": 5, "role": "assistant", "kind": "text", "text": "```persona-view\n{}\n```"}}}
	for _, bus := range []struct {
		name string
		w    io.Writer
	}{{"backed_up", slowWriter{2 * time.Millisecond}}, {"healthy", io.Discard}} {
		b.Run("sync/"+bus.name, func(b *testing.B) {
			peer := rpc.New("manager", bus.w)
			for b.Loop() {
				_ = peer.NotifyContext(context.Background(), "session.inline_view_page", params)
			}
		})
		b.Run("hint/"+bus.name, func(b *testing.B) {
			peer := rpc.New("manager", bus.w)
			var h Hints
			notify := func(ctx context.Context, _, event string, p any) error { return peer.NotifyContext(ctx, event, p) }
			for b.Loop() {
				h.Send("assistant", "session.inline_view_page", params, notify, nil)
			}
			b.StopTimer()
			b.ReportMetric(float64(h.Dropped())/float64(b.N), "dropped/op")
			_ = h.Wait(b.Context())
		})
	}
}
