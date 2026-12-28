package historyadapt

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

func TestStepSourceZone(t *testing.T) {
	f := newStepFixture(t, "group")
	f.h.zone, _ = time.LoadLocation("Asia/Shanghai")
	f.reopen(t)
	if f.sourceView(t).Zone != "Asia/Shanghai" {
		t.Error("missing user zone")
	}
	for _, loc := range []*time.Location{time.Local, nil, time.FixedZone("invalid", 1)} {
		f.h.zone = loc
		cfg := f.h.config.Sources[0]
		plan, _, _ := f.h.assets.LoadPlan(cfg.Name)
		r := &stepRound{host: f.h, assets: f.h.assets, revision: f.h.assets.HistoryRevision(), chats: map[string]*boundChat{}}
		if err := r.offer(t.Context(), history.ArchiveSource{ID: cfg.Name}, cfg, plan, f.owner, f.bind()); err != nil || len(r.sources) > 0 || f.h.logs == 0 {
			t.Errorf("invalid zone offered %v %v", loc, err)
		}
	}
}

func TestStepForegroundPressure(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.waiting = 1
	req, err := f.r.request(t.Context(), f.now)
	if err != nil || len(req.Sources) != 0 {
		t.Fatal("dispatched during pressure", err)
	}
	f.h.waiting = 0
	if len(f.sourceView(t).Chats) != 1 {
		t.Fatal("lost work")
	}
}

func setStepStatus(t *testing.T, f *stepFixture, c *boundChat, state, fill string) {
	t.Helper()
	st := c.checkpoint().Next
	st.State, st.DeferredFill, st.DeferredReason, st.Deferred = state, fill, "local_gap", 1
	st.Cursor = "older"
	if err := f.h.assets.PutHistoryState(c.id, st); err != nil {
		t.Fatal(err)
	}
}

func TestStepModePerChat(t *testing.T) {
	f := newStepFixture(t, "dm", history.HistoryChat{ID: "other", Kind: "dm"})
	s := f.c.source
	setStepStatus(t, f, f.c, history.HistoryDeferred, "local")
	setStepStatus(t, f, s.chats[1], history.HistoryDeferred, "ephemeral")
	f.h.fill = "ephemeral"
	f.reopen(t)
	a, b := f.c, f.c.source.chats[1]
	if !a.view.ModeChanged || a.view.State != history.HistoryRunning || b.view.ModeChanged || b.view.State != history.HistoryDeferred {
		t.Fatal("wrong mode release", a.view, b.view)
	}
	if f.send(t.Context(), stepResponse{Op: "read", Chat: b.view.Ref, Before: b.view.Before}) == nil {
		t.Fatal("read deferred chat")
	}
	if err := f.send(t.Context(), f.issue(t)); err != nil || f.c.view.ModeChanged || f.c.previous.DeferredFill != "" {
		t.Fatal("did not consume mode change", err)
	}
}

func (h *pageHost) HistorySettings(context.Context) *history.KBHistory { return h.config }
func (h *pageHost) Wake()                                              {}
func (f *stepFixture) requeue(t *testing.T) {
	f.h.config.Sources[0].Media = history.KBHistoryMediaOff
	tools, _ := New(f.h)
	t.Helper()
	control := &stepReview{}
	_, err := control.review(t.Context(), f.h, tools, "kb_history_resume", json.RawMessage(`{"source":"private-source","requeue_deferred":true}`), func(context.Context, string) (string, func(func() error) error, error) { return f.owner, f.bind(), nil })
	if err != nil {
		t.Fatal(err)
	}
}

func TestStepRequeuePerChat(t *testing.T) {
	f := newStepFixture(t, "dm", history.HistoryChat{ID: "other", Kind: "dm"}, history.HistoryChat{ID: "healthy", Kind: "dm"})
	setStepStatus(t, f, f.c, history.HistoryDeferred, "local")
	setStepStatus(t, f, f.c.source.chats[1], history.HistoryError, "")
	f.requeue(t)
	f.reopen(t)
	chats := f.c.source.chats
	if !chats[0].view.Requeue || !chats[1].view.Requeue || chats[2].view.Requeue || chats[1].view.State != history.HistoryRunning {
		t.Fatal("wrong requeue scope")
	}
	op := f.issue(t)
	if f.h.raw.Before != "older" {
		t.Fatal("lost cursor")
	}
	f.requeue(t)
	if f.send(t.Context(), op) == nil {
		t.Fatal("consumed newer requeue")
	}
	f.reopen(t)
	if !f.c.view.Requeue {
		t.Fatal("lost newer request")
	}
	if err := f.send(t.Context(), f.issue(t)); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if f.c.view.Requeue || !f.c.source.chats[1].view.Requeue {
		t.Fatal("wrong acknowledgement")
	}
}

// scheduleRetry uses adjacent estimates and three independent budgets.
// The delay itself belongs to the installed program.
func TestStepRetryBudget(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := newStepFixture(t, "dm")
		st := f.c.checkpoint().Next
		st.Stalls = rapid.IntRange(0, 5).Draw(rt, "stalls")
		st.Retries = rapid.IntRange(0, 255).Draw(rt, "retries")
		st.ZeroYieldRetries = rapid.IntRange(0, 7).Draw(rt, "zero")
		st.RetryLast = rapid.Int64Range(0, 15).Draw(rt, "last")
		if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
			rt.Fatal(err)
		}
		f.reopen(t)
		remaining := rapid.Int64Range(0, 16).Draw(rt, "remaining")
		f.h.answer = history.HistoryPage{Retry: true, Deferred: true, Remaining: remaining}
		if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
			rt.Fatal(err)
		}
		stalls := st.Stalls + 1
		if remaining > 0 && remaining < st.RetryLast {
			stalls = 0
		}
		op := stepResponse{Op: "wait", Page: f.r.pending.view.Ref}
		want := history.HistoryDeferred
		if stalls < 6 && st.ZeroYieldRetries < 7 && st.Retries < 255 {
			if f.send(t.Context(), op) == nil {
				rt.Fatal("discarded a retryable page")
			}
			op.UntilWait = f.now.Add(time.Minute)
			want = history.HistoryPaused
		}
		if err := f.send(t.Context(), op); err != nil {
			rt.Fatal(err)
		}
		got := f.c.previous
		if got.State != want || got.Stalls != stalls || got.Retries != st.Retries+1 || got.ZeroYieldRetries != st.ZeroYieldRetries+1 || got.RetryLast != remaining {
			rt.Fatal("retry mismatch", got)
		}
	})
}

func TestStepSearchKeepsRelease(t *testing.T) {
	for _, release := range []string{"mode", "requeue"} {
		t.Run(release, func(t *testing.T) {
			f := newStepFixture(t, "group")
			setStepStatus(t, f, f.c, history.HistoryDeferred, "local")
			if release == "mode" {
				f.h.fill = "ephemeral"
			} else {
				f.requeue(t)
			}
			f.reopen(t)
			f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "8", At: f.now, Mine: true})
			f.reopen(t)
			c := f.c.view
			if c.State != history.HistoryRunning || c.ModeChanged != (release == "mode") || c.Requeue != (release == "requeue") {
				t.Fatal("source search consumed chat release", c)
			}
			f.h.answer = history.HistoryPage{}
			if err := f.send(t.Context(), stepResponse{Op: "read", Chat: c.Ref, Before: c.Before}); err != nil {
				t.Fatal(err)
			}
			if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Finish: true}); err != nil || f.c.view.ModeChanged || f.c.view.Requeue {
				t.Fatal("release persisted after chat result", err)
			}
		})
	}
}

func TestStepErrorScope(t *testing.T) {
	for _, code := range []string{"forbidden", "permission_denied", "no_permission", "not_member", "conversation_not_member", "query", "gone", "not_found", "conversation_not_found"} {
		t.Run(code, func(t *testing.T) {
			f := newStepFixture(t, "dm", history.HistoryChat{ID: "other", Kind: "dm"})
			f.h.readErr = connectorFailure(code, true)
			if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
				t.Fatal(err)
			}
			if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref}); err != nil {
				t.Fatal(err)
			}
			if !f.c.previous.Finished() || f.c.source.view.State == history.HistoryPaused {
				t.Fatal("a chat error stopped the source")
			}
		})
	}
}

func TestStepRetryFirstEstimate(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.answer = history.HistoryPage{Deferred: true, Retry: true, Remaining: 4}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref, UntilWait: f.now.Add(time.Minute)}); err != nil || f.c.previous.Stalls != 1 {
		t.Fatal("treated the first estimate as progress", err)
	}
}
