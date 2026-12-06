package promisecheck

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeHost struct {
	mu       sync.Mutex
	eligible bool
	reply    string
	items    []proto.Item
	queued   []string
	queuedCh chan struct{}
	queueErr error
	lastErr  error
}

func (h *fakeHost) Eligible(context.Context, string, string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.eligible
}
func (h *fakeHost) LastTurn(context.Context, string, string) (string, []proto.Item, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reply, h.items, h.lastErr
}
func (h *fakeHost) SameTurn(proto.Session, proto.Session) bool { return true }
func (h *fakeHost) QueueReminder(_ context.Context, _, _, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.queueErr != nil {
		return h.queueErr
	}
	h.queued = append(h.queued, text)
	if h.queuedCh != nil {
		h.queuedCh <- struct{}{}
	}
	return nil
}
func (h *fakeHost) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.queued)
}

func testModule(t *testing.T, reply string, items []proto.Item, eligible bool) (*Module, *platformtest.FakeBase, *fakeHost) {
	t.Helper()
	base := platformtest.NewBase(t)
	now := time.Now().UTC()
	base.SetSessions("box", proto.Session{
		MachineID: "box", SessionID: "main", Assistant: true, Status: proto.StatusDone, UpdatedAt: now,
	})
	host := &fakeHost{eligible: eligible, reply: reply, items: items}
	ids := func(ref agentref.Ref) assistantwire.SessionRef {
		return assistantwire.SessionRef{MachineID: "box", SessionID: "main"}
	}
	return NewModule(base, host, ids), base, host
}

func TestPromiseCheckSettledLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, reply, tool, input string
		failed, ineligible       bool
		want                     int
	}{
		{name: "hit", reply: "我会跟进报告落地。", want: 1},
		{name: "no promise", reply: "报告已经完成。"},
		{name: "recorded", reply: "我会跟进报告落地。", tool: "todo_create"},
		{name: "outside scope", reply: "我会跟进普通任务落地。", ineligible: true},
		{name: "deferred arrangement", reply: observedDeferredDrillPromise, want: 1},
		{name: "deferred owner update", reply: observedDeferredCardPromise, want: 1},
		{name: "deferred todo recorded", reply: observedDeferredCardPromise, tool: "todo_create"},
		{name: "deferred scheduled", reply: observedDeferredDrillPromise, tool: "schedule_followup"},
		{name: "deferred failed todo", reply: observedDeferredCardPromise, tool: "todo_create", failed: true, want: 1},
		{name: "deferred quoted", reply: "用户原话：" + observedDeferredCardPromise},
		{name: "timed unrecorded", reply: observedTimedReviewPromise, want: 1},
		{name: "observed timed parked", reply: observedTimedReviewPromise, tool: "task_review", input: `{"verdict":"parked","until":"2026-12-06T12:00:00+08:00"}`},
		{name: "timed failed parked", reply: observedTimedReviewPromise, tool: "task_review", input: `{"verdict":"parked","until":"2026-12-06T12:00:00+08:00"}`, failed: true, want: 1},
		{name: "timed no parked deadline", reply: observedTimedReviewPromise, tool: "task_review", input: `{"verdict":"parked"}`, want: 1},
		{name: "timed other verdict", reply: observedTimedReviewPromise, tool: "task_review", input: `{"verdict":"accepted","until":"2026-12-06T12:00:00+08:00"}`, want: 1},
		{name: "generic owner update", reply: "有结果我告诉你。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Check this report."}}
			if tc.tool != "" {
				input := tc.input
				if input == "" {
					input = `{}`
				}
				items = append(items, promiseTestItems(tc.tool, input, tc.failed)...)
			}
			items = append(items, proto.Item{Role: "assistant", Kind: proto.KindText, Text: tc.reply})
			m, _, host := testModule(t, tc.reply, items, !tc.ineligible)
			ctx := context.Background()
			m.Check(ctx, "box", "main")
			m.Check(ctx, "box", "main")
			if got := host.count(); got != tc.want {
				t.Fatalf("queued %d reminders want %d", got, tc.want)
			}
			// A later turn with the same promise is deduplicated by the durable receipt.
			m.Check(ctx, "box", "main")
			if got := host.count(); got != tc.want {
				t.Fatalf("duplicate across turns: %d", got)
			}
		})
	}
}

func TestPromiseCheckDeduplicationAndQueueFailure(t *testing.T) {
	m, base, host := testModule(t, "我会跟进第一份报告。", nil, true)
	ctx := context.Background()
	m.Check(ctx, "box", "main")
	if got := host.count(); got != 1 {
		t.Fatalf("first promise queued %d", got)
	}
	// A new promise has a new fingerprint and may remind once.
	host.mu.Lock()
	host.reply = "我会跟进第二份报告。"
	host.mu.Unlock()
	m.Check(ctx, "box", "main")
	if got := host.count(); got != 2 {
		t.Fatalf("different promise queued %d", got)
	}
	// A new module over the same store behaves like restart or compaction.
	restarted := NewModule(base, host, m.ids)
	restarted.Check(ctx, "box", "main")
	if got := host.count(); got != 2 {
		t.Fatalf("restart repeated a promise: %d", got)
	}
	host.mu.Lock()
	host.reply = "我会跟进第三份报告。"
	host.queueErr = errors.New("queue unavailable")
	host.mu.Unlock()
	m.Check(ctx, "box", "main")
	host.mu.Lock()
	host.queueErr = nil
	host.mu.Unlock()
	m.Check(ctx, "box", "main")
	if got := host.count(); got != 3 {
		t.Fatalf("failed enqueue did not roll back the receipt: %d", got)
	}
}

func TestPromiseCheckSkipsUnsettledOrChangedTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*proto.Session)
	}{
		{"archived", func(s *proto.Session) { s.Archived = true }},
		{"starting", func(s *proto.Session) { s.Starting = true }},
		{"turn error", func(s *proto.Session) { s.TurnError = "failed" }},
		{"working", func(s *proto.Session) { s.Status = proto.StatusWorking }},
		{"not assistant", func(s *proto.Session) { s.Assistant = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, base, host := testModule(t, "我会跟进报告。", nil, true)
			_, _ = base, m
			base.SetSessions("box")
			row := proto.Session{MachineID: "box", SessionID: "main", Assistant: true, Status: proto.StatusDone}
			tc.mutate(&row)
			base.SetSessions("box", row)
			m.Check(context.Background(), "box", "main")
			if got := host.count(); got != 0 {
				t.Fatalf("queued %d for %s", got, tc.name)
			}
		})
	}
}

// kernelPorts are the seam's test ports.
type kernelPorts struct{}

func (*kernelPorts) Install(r seam.Route)                    { r.Accept(&kernelPorts{}) }
func (*kernelPorts) VisitRoute(string, http.HandlerFunc)     {}
func (*kernelPorts) Full(*http.Request) bool                 { return true }
func (*kernelPorts) Write(http.ResponseWriter, error, error) {}
func (*kernelPorts) Report(*http.Request, defect.Defect)     {}

func TestPromiseCheckRegistersSettledHook(t *testing.T) {
	m, _, host := testModule(t, "我会跟进报告。", nil, true)
	host.queuedCh = make(chan struct{}, 1)
	reg := seam.NewRegistry(&kernelPorts{}, &kernelPorts{}, &kernelPorts{}, &kernelPorts{})
	reg.Register(m)
	reg.Seal()
	ref := domaintest.Ok(t, agentref.ParseRef("box", "main"))
	reg.TurnSettled(context.Background(), ref)
	select {
	case <-host.queuedCh:
	case <-time.After(5 * time.Second):
	}
	if got := host.count(); got != 1 {
		t.Fatalf("settled hook queued %d reminders; registration missing", got)
	}
}
