package manualreview

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type reviewFixture struct {
	parent    book.Todo
	signals   []supervisequeue.Signal
	closed    []string
	failClose bool
	t         *testing.T
}

func newFixture(t *testing.T) *reviewFixture {
	return &reviewFixture{t: t, parent: book.Todo{ID: "parent", Agents: []book.TodoAgent{{MachineID: "box", SessionID: "author"}}, Supervision: &book.Supervision{Supervisor: "lead"}}}
}

func (f *reviewFixture) host() Host {
	return NewHost(func(_ context.Context, id string, guard func(book.Todo) bool, edit func(*book.Supervision) bool, _ ...db.TodoSupervisionGuard) (book.Supervision, bool, error) {
		changed := id == f.parent.ID && guard(f.parent) && edit(f.parent.Supervision)
		return *f.parent.Supervision.Clone(), changed, nil
	}, func(_ context.Context, id, mid, sid, cwd, agent, via string) error {
		at := time.Now()
		f.parent.Agents = append(f.parent.Agents, book.TodoAgent{MachineID: mid, SessionID: sid, Source: book.SourceReview, Via: via, ReleasedAt: &at})
		return nil
	}, func(g supervisequeue.Signal) { f.signals = append(f.signals, g) }, f)
}

func (f *reviewFixture) Call(ctx context.Context, machine, method string, params, out any) error {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second || ctx.Err() != nil {
		f.t.Fatal("cleanup must have a fresh bounded context")
	}
	if machine != "box" || params.(map[string]any)["session_id"] != "fresh" {
		f.t.Fatal("cleanup targeted another session")
	}
	f.closed = append(f.closed, method)
	if method == "session.close" && f.failClose {
		return errors.New("close failed")
	}
	return nil
}
func (f *reviewFixture) EndSessionCards(string, string) {}
func (f *reviewFixture) Logf(string, ...any)            {}

func TestReviewRecovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session proto.Session
		elapsed time.Duration
		missing bool
		want    string
	}{
		{"unread", proto.Session{State: proto.StateUnread}, time.Minute, false, "completed"},
		{"stale unread", proto.Session{State: proto.StateUnread}, 0, false, "running"},
		{"interrupted", proto.Session{Status: proto.StatusInterrupted}, time.Second, false, "failed"},
		{"startup", proto.Session{}, time.Second, true, "running"},
		{"missing", proto.Session{}, offlineGrace, true, "failed"},
		{"blocked", proto.Session{Status: proto.StatusBlocked}, time.Hour, false, "failed"},
		{"working", proto.Session{Status: proto.StatusWorking}, time.Hour, false, "failed"},
		{"starting", proto.Session{Starting: true}, time.Hour, false, "failed"},
		{"offline status", proto.Session{Status: proto.StatusOffline}, time.Minute, false, "failed"},
		{"offline state", proto.Session{State: proto.StateOffline}, time.Minute, false, "failed"},
		{"reconnected", proto.Session{State: proto.StateOffline}, time.Minute, false, "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			h := f.host()
			ref := NewRef("parent", "slot").WithSession("box", "fresh")
			start := time.Now().UTC()
			if err := h.Reserve(ctx, ref, start); err != nil {
				t.Fatal(err)
			}
			if err := h.Bind(ctx, ref, "/work", "runtime"); err != nil {
				t.Fatal(err)
			}
			now := start.Add(tc.elapsed)
			row := tc.session
			row.UpdatedAt = now
			sweep := func() {
				t.Helper()
				err := h.Reconcile(ctx, f.parent, now, time.Minute, time.Hour, func(context.Context, string, string) (proto.Session, bool) { return row, !tc.missing }, func(ctx context.Context, mid, sid string) {
					if mid != "box" || sid != "fresh" {
						t.Fatal("wrong session")
					}
					if err := h.Record(ctx, ref, "done", "PASS", nil, now, false); err != nil {
						t.Fatal(err)
					}
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			sweep()
			if row.State == proto.StateOffline || row.Status == proto.StatusOffline {
				if !f.parent.Supervision.HasRunningReview() {
					t.Fatal("one offline reading released slot")
				}
				f.parent.Supervision = book.SupervisionFromRow(f.parent.Supervision.Row("parent"))
				now = now.Add(offlineGrace)
				if tc.name == "reconnected" {
					row = proto.Session{Status: proto.StatusWorking}
				}
				sweep()
			}
			sweep()
			slot := f.parent.Supervision.ReviewSlots[0]
			if slot.State != tc.want {
				t.Fatalf("got %s want %s", slot.State, tc.want)
			}
			if tc.want == "running" {
				if len(f.signals) != 0 || !slot.OfflineSince.IsZero() {
					t.Fatal("unexpected notice or stale timer")
				}
			} else if len(f.signals) != 1 || f.signals[0].Todo != "parent" || tc.want == "failed" && f.signals[0].Report != supervisequeue.UpReportBlocked || f.parent.Supervision.CanReview() != nil {
				t.Fatalf("unsettled review: %+v", f.signals)
			}
		})
	}
}

func TestReviewCleansOnlyUnboundFreshSessions(t *testing.T) {
	for _, failure := range []string{"bind", "link", "existing", "start receipt"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			h := f.host()
			ref := NewRef("parent", "slot")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sid := "fresh"
			switch failure {
			case "bind":
				update := h.update
				count := 0
				h.update = func(ctx context.Context, id string, guard func(book.Todo) bool, edit func(*book.Supervision) bool, g ...db.TodoSupervisionGuard) (book.Supervision, bool, error) {
					count++
					if count == 2 {
						cancel()
						return book.Supervision{}, false, errors.New("write failed")
					}
					return update(ctx, id, guard, edit, g...)
				}
			case "link":
				f.failClose = true
				h.link = func(context.Context, string, string, string, string, string, string) error {
					cancel()
					return errors.New("link failed")
				}
			case "existing":
				sid = "author"
			}
			err := h.Start(ctx, ref, time.Minute, time.Second, func(ctx context.Context, _ string) error {
				return h.Launch(ctx, &Launches{}, f.parent, ref, "box", "/work", func() (proto.Session, error) {
					started := proto.Session{SessionID: sid}
					if failure == "start receipt" {
						return started, errors.New("permission check failed")
					}
					return started, nil
				})
			})
			if err == nil || f.parent.Supervision.CanReview() != nil || len(f.signals) != 1 {
				t.Fatalf("failed start: %v %+v", err, f.signals)
			}
			want := []string{"session.close"}
			if failure == "link" {
				want = append(want, "session.stop")
			}
			if failure == "existing" {
				want = nil
			}
			if !slices.Equal(f.closed, want) {
				t.Fatalf("cleanup: %v want %v", f.closed, want)
			}
		})
	}
}

func TestReviewFastReportWaitsForLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		h := f.host()
		pending := &Launches{}
		ref := NewRef("parent", "slot")
		if err := h.Reserve(t.Context(), ref, time.Now()); err != nil {
			t.Fatal(err)
		}
		linked := make(chan struct{})
		ready := make(chan struct{})
		result := make(chan error, 1)
		original := h.link
		h.link = func(ctx context.Context, id, mid, sid, cwd, agent, via string) error {
			close(ready)
			<-linked
			return original(ctx, id, mid, sid, cwd, agent, via)
		}
		go func() {
			result <- h.Launch(t.Context(), pending, f.parent, ref, "box", "/work", func() (proto.Session, error) { return proto.Session{SessionID: "fresh"}, nil })
		}()
		<-ready
		received := make(chan bool, 1)
		go func() {
			pending.Wait(t.Context(), "box", "fresh", nil)
			found, ok := Find(map[string]book.Todo{"parent": f.parent}, "box", "fresh")
			received <- ok && h.Record(t.Context(), found, "done", "PASS", nil, time.Now(), false) == nil
		}()
		pending.Wait(t.Context(), "box", "other", nil)
		synctest.Wait()
		select {
		case <-received:
			t.Fatal("report resolved before durable link")
		default:
		}
		close(linked)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if !<-received || len(f.signals) != 1 || f.signals[0].Todo != "parent" {
			t.Fatal("early report lost")
		}
	})
}
