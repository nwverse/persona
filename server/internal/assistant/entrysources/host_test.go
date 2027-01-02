package entrysources

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()

	t.Run("nil guests fails closed on Tool and logs on CardDecisions", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			guests func() *meetingbook.Port
		}{
			{"omitted", nil},
			{"nil getter return", func() *meetingbook.Port { return nil }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &ledgerStore{MemStore: &platformtest.MemStore{}}
				h := &fakeHost{store: st, owner: "box"}
				entriesComp := entries.New(&fakeEntriesHost{st: &listEntriesStore{MemStore: &platformtest.MemStore{}, h: h}})
				c := New(h, WithCollaborators(tc.guests, func() *entries.Component { return entriesComp }, nil, nil, nil, nil, nil))

				guest, err := c.isGuest(ctx, "box", "conv-main")
				if !errors.Is(err, errGuestBookUnavailable) || guest {
					t.Fatalf("isGuest = (%v, %v), want (false, errGuestBookUnavailable)", guest, err)
				}
				for _, tool := range []string{"decisions_query", "decision_record"} {
					out, err := c.Tool(ctx, "box", "conv-main", tool, json.RawMessage(`{}`))
					if out != "" || err == nil || err.Error() != "entries are only available in the owner's assistant conversations" {
						t.Fatalf("Tool(%s) = (%q, %v), want refusal", tool, out, err)
					}
				}
				if len(st.appended) != 0 {
					t.Fatalf("unexpected appends on refused tool: %+v", st.appended)
				}
				// CardDecisions keeps root's isGuest semantics: log the error without panicking.
				ix := releaseCard()
				ix.Questions = ix.Questions[:1]
				if err := c.CardDecisions(ctx, ix, proto.Resolution{Answers: map[string]string{"Which release path?": "Stage"}}, "resolved"); err != nil {
					t.Fatalf("CardDecisions: %v", err)
				}
				if !slices.Contains(h.calls, "Logf assistant: guest book unavailable") {
					t.Fatalf("expected guest book error log, got %v", h.calls)
				}
			})
		}
	})

	t.Run("nil entries fails closed without panicking", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			entriesComp func() *entries.Component
		}{
			{"omitted", nil},
			{"nil getter return", func() *entries.Component { return nil }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &ledgerStore{MemStore: &platformtest.MemStore{}}
				h := &fakeHost{store: st, owner: "box"}
				guests := newGuestPort(&platformtest.MemStore{})
				c := New(h, WithCollaborators(func() *meetingbook.Port { return guests }, tc.entriesComp, nil, nil, nil, nil, nil))

				out, err := c.Tool(ctx, "box", "conv-main", "decisions_query", json.RawMessage(`{}`))
				if out != "" || !errors.Is(err, errEntriesUnavailable) {
					t.Fatalf("decisions_query = (%q, %v), want errEntriesUnavailable", out, err)
				}
			})
		}
	})

	t.Run("outward context fails closed on Tool", func(t *testing.T) {
		r := newRig()
		outwardCtx := requestrole.WithOutward(ctx)
		for _, tool := range []string{"decisions_query", "decision_record"} {
			out, err := r.c.Tool(outwardCtx, "box", "conv-main", tool, json.RawMessage(`{}`))
			if out != "" || err == nil || err.Error() != "entries are only available in the owner's assistant conversations" {
				t.Fatalf("Tool(%s) under outward ctx = (%q, %v), want refusal", tool, out, err)
			}
		}
		if len(r.store.appended) != 0 {
			t.Fatalf("unexpected appends under outward ctx: %+v", r.store.appended)
		}
	})

	t.Run("nil todos, supervisors, directions, and convProjects fail closed without panicking", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opt  Option
		}{
			{"all omitted", nil},
			{"all nil getters", WithCollaborators(
				func() *meetingbook.Port { return nil },
				func() *entries.Component { return nil },
				func() *todobook.Book { return nil },
				nil,
				func(context.Context) *supervisionstore.Directory { return nil },
				func() *direction.Owner { return nil },
				func() *convproject.Book { return nil },
			)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &ledgerStore{MemStore: &platformtest.MemStore{}}
				h := &fakeHost{store: st, owner: "box"}
				c := New(h, tc.opt)

				ix := proto.Interaction{
					MachineID: "box",
					SessionID: "lead",
					TodoID:    wireids.TodoID("todo-1"),
					CreatedAt: createdAt,
				}
				projects, tags, exp, err := c.cardDecisionScopeAndMeta(ctx, ix)
				if err != nil || len(projects) != 0 || !slices.Equal(tags, []string{"todo:todo-1"}) || !exp.Equal(expiry) {
					t.Fatalf("cardDecisionScopeAndMeta = (%v, %v, %v, %v), want ([], [todo:todo-1], %v)", projects, tags, exp, err, expiry)
				}
				if c.isLeader(ctx, "lead") {
					t.Fatal("nil supervisors must report non-leader")
				}
				if slug := c.leaderBoundProjectSlug(ctx, "lead"); slug != "" {
					t.Fatalf("nil directions/convProjects must return empty slug, got %q", slug)
				}
			})
		}
	})

	t.Run("leaderBoundProjectSlug falls back to convProjects and ignores ended directions", func(t *testing.T) {
		st := &platformtest.MemStore{}
		ended := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		_ = st.PutSetting(ctx, settings.DirectionsKey, map[string]*direction.Direction{
			"lead-conv":  {By: direction.ByUser},
			"lead-ended": {Project: "old-proj", EndedAt: &ended, By: direction.ByUser},
		})
		convBook := &convproject.Book{}
		convBook.Install(map[string]string{"lead-conv": "conv-proj", "lead-ended": "conv-proj"})

		dirOwner := direction.New(directionCore{st: st}, time.Now, time.AfterFunc)
		h := &fakeHost{store: st, owner: "box"}
		c := New(h, WithCollaborators(
			nil,
			nil,
			nil,
			nil,
			nil,
			func() *direction.Owner { return dirOwner },
			func() *convproject.Book { return convBook },
		))

		if got := c.leaderBoundProjectSlug(ctx, "lead-conv"); got != "conv-proj" {
			t.Fatalf("lead-conv slug = %q, want conv-proj", got)
		}
		if got := c.leaderBoundProjectSlug(ctx, "lead-ended"); got != "" {
			t.Fatalf("ended direction slug = %q, want empty", got)
		}
		if got := c.leaderBoundProjectSlug(ctx, "unknown"); got != "" {
			t.Fatalf("unknown direction slug = %q, want empty", got)
		}
	})

	t.Run("cardTodoScope invokes loadTodos when wired", func(t *testing.T) {
		loadCalls := 0
		book := seedTodoBook(map[string]*todobook.Todo{
			"todo-1": {ID: "todo-1", Project: "alpha", DirectionID: "dir-1", Supervision: &todobook.Supervision{Supervisor: "lead"}},
		}, nil)
		h := &fakeHost{store: &platformtest.MemStore{}, owner: "box"}
		c := New(h, WithCollaborators(
			nil,
			nil,
			func() *todobook.Book { return book },
			func(context.Context) error { loadCalls++; return nil },
			nil,
			nil,
			nil,
		))

		id, project, supervisor, dir := c.cardTodoScope(ctx, "todo-1", "box", "conv-main")
		if loadCalls != 1 || id != "todo-1" || project != "alpha" || supervisor != "lead" || dir != "dir-1" {
			t.Fatalf("got (%q, %q, %q, %q) loadCalls=%d", id, project, supervisor, dir, loadCalls)
		}
	})
}
