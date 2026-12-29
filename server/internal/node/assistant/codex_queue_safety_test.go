package assistant

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A steer reaches the running turn independently of the queue delete.
// Lose the reply to either operation once, while retaining the wire state.
type pendingQueue struct {
	codexWire
	lost, pending, client string
	unknown               bool
	steers                []string
}

func (w *pendingQueue) ThreadSnapshot() (string, string, string) { return "thread", "turn", "" }
func (w *pendingQueue) TurnStarted(string)                       { panic("unexpected start") }
func (w *pendingQueue) CachedWant(string) ([]string, bool)       { return nil, false }
func (w *pendingQueue) RememberTexts(string, []string, string)   {}
func (w *pendingQueue) SendNowDoubt(string) (string, string, bool) {
	return w.pending, w.client, w.unknown
}
func (w *pendingQueue) SetSendNowDoubt(_, id, cid string, unknown bool) {
	w.pending, w.client, w.unknown = id, cid, unknown
}
func (w *pendingQueue) rpc(ctx context.Context, method string, p json.RawMessage, out any) error {
	if method == "turn/steer" {
		var req struct{ Input []json.RawMessage }
		if err := json.Unmarshal(p, &req); err != nil {
			return err
		}
		w.steers = append(w.steers, NewCodexQueueEntry("", "", req.Input).Text())
	}
	if w.lost == method {
		w.lost = ""
		return context.DeadlineExceeded
	}
	if method == "turn/steer" {
		return nil
	}
	if method == "thread/queue/delete" && out == nil {
		out = new(json.RawMessage)
	}
	return w.call(ctx, method, p, out)
}

func wantPendingDelivery(t *testing.T, err error) {
	t.Helper()
	e, ok := err.(*rpc.Error)
	var data struct{ Delivered string }
	if !ok || e.Code != "send_now_in_doubt" || json.Unmarshal(e.Data, &data) != nil || data.Delivered != "unknown" {
		t.Fatalf("want unknown delivery, got %v", err)
	}
}

func TestCodexSendNowLostSteerReceipt(t *testing.T) {
	w := &pendingQueue{lost: "turn/steer"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}
	for range 2 {
		wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	}
	if !w.unknown || !slices.Equal(w.steers, []string{"A"}) || len(w.writes) != 0 || len(w.entries) != 2 {
		t.Fatalf("steers=%v writes=%v pending=%q", w.steers, w.writes, w.pending)
	}
	// An absent submission cannot prove delivery or authorize steering B on this retry.
	w.entries = w.entries[1:]
	wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	if w.pending != "" || len(w.steers) != 1 || len(w.writes) != 0 {
		t.Fatalf("retry changed the next row: %+v", w)
	}
}

func TestCodexSendNowExplicitRejectionClearsPending(t *testing.T) {
	w := &pendingQueue{}
	w.entries = []CodexQueueEntry{wireEntry("a", "A")}
	rejected := &nodekit.CodexError{Message: "turn ended"}
	call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
		if m == "turn/steer" {
			return rejected
		}
		return w.rpc(ctx, m, p, out)
	}
	if err := CodexSendNow(t.Context(), call, w); err != rejected || w.pending != "" || len(w.writes) != 0 {
		t.Fatalf("rejected steer: %v %+v", err, w)
	}
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil || len(w.entries) != 0 || len(w.steers) != 1 {
		t.Fatalf("retry: %v %+v", err, w)
	}
}

func TestCodexQueueReorderAfterSteer(t *testing.T) {
	w := &pendingQueue{lost: "thread/queue/delete"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}
	wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	_, err := CodexEditQueue(t.Context(), w.rpc, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
	wantPendingDelivery(t, err)
	if w.pending != "id-a" || w.unknown || len(w.writes) != 0 {
		t.Fatalf("lost pending removal: %+v", w)
	}
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.steers, []string{"A"}) || !slices.Equal(wireTags(w.entries), []string{"b"}) || w.pending != "" {
		t.Fatalf("steers=%v remaining=%v", w.steers, wireTags(w.entries))
	}
}

func TestCodexQueueReorderNeverDropsKeptInputs(t *testing.T) {
	w := &pendingQueue{lost: "thread/queue/add"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}
	_, err := CodexEditQueue(t.Context(), w.rpc, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
	if w.lost != "" || refusalCode(err) != "queue_edit_in_doubt" || len(w.writes) != 0 || !slices.Equal(wireTags(w.entries), []string{"a", "b"}) {
		t.Fatalf("error=%v writes=%v remaining=%v", err, w.writes, wireTags(w.entries))
	}
}

func TestCodexQueueDeleteRequiresOriginalSubmission(t *testing.T) {
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("old", "check")}}
	expected, _ := w.listed()
	revision := CodexQueueRevision("thread", w.entries)
	w.entries = []CodexQueueEntry{wireEntry("new", "check")}
	for _, stale := range []string{revision, "", CodexQueueRevision("other", w.entries)} {
		_, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{}, expected, stale)
		want := "queue_changed"
		if stale == "" {
			want = "queue_attachment_identity_required"
		}
		if refusalCode(err) != want || len(w.writes) != 0 || !slices.Equal(wireTags(w.entries), []string{"new"}) {
			t.Fatalf("stale delete: %v remaining=%v", err, wireTags(w.entries))
		}
	}
	_, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{}, expected, CodexQueueRevision("thread", w.entries))
	if err != nil || len(w.entries) != 0 {
		t.Fatalf("current delete: %v remaining=%v", err, wireTags(w.entries))
	}
}

// Fail one step of a mixed reorder and deletion. The omitted C stays until
// both moves have finished. A timeout can happen on either side of a write.
func TestCodexQueueMoveFailureWindows(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   int
		mode string
		want string
	}{
		{"lost add receipt", 1, "after", "abc"},
		{"missing add id", 1, "empty", "abc"},
		{"cleanup unavailable", 1, "offline", "abcb"},
		{"taken before removal", 2, "taken", "ac"},
		{"taken and undo failed", 2, "undo", "acb"},
		{"missing delete receipt", 2, "empty", "abcb"},
		{"delete still pending", 2, "before", "abcb"},
		{"delete committed", 2, "after", "acb"},
		{"second add failed", 3, "before", "acb"},
		{"second delete pending", 4, "before", "acba"},
		{"second delete committed", 4, "after", "cba"},
		{"omitted deletion failed", 5, "before", "cba"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B"), wireEntry("c", "C")}}
			step := 0
			call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
				if m == "thread/queue/list" {
					if step > 0 && tc.mode == "offline" {
						return context.DeadlineExceeded
					}
					return w.call(ctx, m, p, out)
				}
				step++
				if step == tc.at {
					switch tc.mode {
					case "before":
						return context.DeadlineExceeded
					case "after", "offline":
						if err := w.call(ctx, m, p, out); err != nil {
							t.Fatal(err)
						}
						return context.DeadlineExceeded
					case "empty":
						if m == "thread/queue/add" {
							if err := w.call(ctx, m, p, new(json.RawMessage)); err != nil {
								t.Fatal(err)
							}
						}
						return nil
					case "taken", "undo":
						w.entries = slices.Delete(w.entries, 1, 2)
					}
				} else if step > tc.at && tc.mode == "undo" {
					return context.DeadlineExceeded
				}
				return w.call(ctx, m, p, out)
			}
			_, err := CodexEditQueue(t.Context(), call, w, "thread", []int{1, 0}, []string{"A", "B", "C"}, CodexQueueRevision("thread", w.entries))
			if got := strings.Join(wireTags(w.entries), ""); refusalCode(err) != "queue_edit_in_doubt" || got != tc.want {
				t.Fatalf("step=%d err=%v queue=%s want=%s", step, err, got, tc.want)
			}
			if len(w.entries) == 4 {
				_, err = CodexEditQueue(t.Context(), w.call, w, "thread", []int{0, 1, 2}, ListedCodexQueueTexts(w.entries), CodexQueueRevision("thread", w.entries))
				if err != nil || len(w.entries) != 3 {
					t.Fatalf("remove extra copy: %v %v", err, wireTags(w.entries))
				}
			}
		})
	}
}

func TestCodexQueueExtraPictureCanBeRemoved(t *testing.T) {
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "A"), wireEntry("p", ""), wireEntry("b", "B")}}
	call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
		if m == "thread/queue/delete" && strings.Contains(string(p), "id-p") {
			return context.DeadlineExceeded
		}
		return w.call(ctx, m, p, out)
	}
	_, err := CodexEditQueue(t.Context(), call, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
	shown := ListedCodexQueueTexts(w.entries)
	if refusalCode(err) != "queue_edit_in_doubt" || !slices.Equal(shown, []string{"A", "B", "📎"}) {
		t.Fatalf("error=%v shown=%q", err, shown)
	}
	_, err = CodexEditQueue(t.Context(), w.call, w, "thread", []int{0, 1}, shown, CodexQueueRevision("thread", w.entries))
	if err != nil || strings.Join(wireTags(w.entries), "") != "apb" || w.entries[1].ID() != "id-p" {
		t.Fatalf("error=%v entries=%v", err, w.entries)
	}
}

func TestCodexQueueLegacyTextBesideAttachment(t *testing.T) {
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "same"), NewCodexQueueEntry("plain", "", []json.RawMessage{json.RawMessage(`{"type":"text","text":"same"}`)})}}
	_, err := CodexEditQueue(t.Context(), w.call, w, "thread", nil, []string{"same", "same"}, "")
	if refusalCode(err) != "queue_attachment_identity_required" || len(w.writes) != 0 {
		t.Fatalf("mixed delete: %v %v", err, w.writes)
	}
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	if !strings.Contains(rec.Body.String(), "附件") {
		t.Fatalf("missing attachment guidance: %s", rec.Body.String())
	} // i18n-ignore
	_, err = CodexEditQueue(t.Context(), w.call, w, "thread", []int{0}, []string{"same", "same"}, "")
	if err != nil || len(w.entries) != 1 || w.entries[0].ID() != "id-a" {
		t.Fatalf("legacy text: %v %v", err, w.entries)
	}
}
