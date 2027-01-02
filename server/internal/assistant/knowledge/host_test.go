package knowledge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

type stubPurposeModeler struct {
	called []string
	client *ai.Client
}

func (s *stubPurposeModeler) PurposeModel(id string) *ai.Client {
	s.called = append(s.called, id)
	return s.client
}

type stubInboxLookup struct {
	items []ChatInboxItem
}

func (s *stubInboxLookup) OfChat(_ context.Context, _ *kb.Chat) []ChatInboxItem {
	return s.items
}

type stubEveningClocker struct {
	hour, minute int
	sawDeadline  bool
}

func (s *stubEveningClocker) EveningClock(ctx context.Context) (int, int) {
	_, s.sawDeadline = ctx.Deadline()
	return s.hour, s.minute
}

// TestNilCollaboratorsFailClosed verifies that omitting any Options collaborator or wiring getters that return nil
// never panics and fails closed on every boundary (sensitive document gating, transcription readiness, purpose model,
// chat inbox lookup, and evening recap clock).
func TestNilCollaboratorsFailClosed(t *testing.T) {
	cases := []struct {
		name string
		opts func(dir string) Options
	}{
		{
			name: "zero_options",
			opts: func(dir string) Options { return Options{Dir: dir} },
		},
		{
			name: "getters_return_nil",
			opts: func(dir string) Options {
				return Options{
					Dir:                  dir,
					Models:               func() PurposeModeler { return nil },
					InboxChats:           func() ChatInboxLookup { return nil },
					EveningClockProvider: func() EveningClocker { return nil },
					TranscriptionReady:   nil,
					ExtensionGrant:       func(context.Context, string) DocGrant { return nil },
				}
			},
		},
		{
			name: "model_returns_nil_client",
			opts: func(dir string) Options {
				return Options{
					Dir:    dir,
					Models: func() PurposeModeler { return &stubPurposeModeler{client: nil} },
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFakeHub()
			f.SetStore(&platformtest.MemStore{})
			f.hello.KB = &assistantwire.KBSettings{}
			f.logf = testLogf(t)
			o := tc.opts(t.TempDir())
			o.HandleFallback = f.HandleFallback
			o.Connected = f.Connected
			c := New(f, o)
			reg := seam.NewRegistry(f, f, f, f)
			reg.Register(NewModule(c))
			reg.Seal()
			t.Cleanup(c.End)

			// PurposeModel: returns nil (and never a typed-nil kb.Model) so kbCounted also stays nil.
			if got := c.kbModel("kb"); got != nil {
				t.Fatalf("kbModel = %#v, want nil", got)
			}
			if got := kbCounted("kb", c.kbModel("kb")); got != nil {
				t.Fatalf("kbCounted(nil) = %#v, want nil", got)
			}

			// InboxChats: returns nil without panicking.
			chat := &kb.Chat{ID: "c1", Source: "lark", SourceID: "oc_1"}
			if got := c.kbChatInbox(ctx, chat, "", time.UTC); got != nil {
				t.Fatalf("kbChatInbox = %#v, want nil", got)
			}

			// EveningClockProvider: returns (-1, -1) so kb.Engine falls back to 21:30.
			if h, m := c.eveningClock(); h != -1 || m != -1 {
				t.Fatalf("eveningClock = (%d, %d), want (-1, -1)", h, m)
			}

			// TranscriptionReady: fails closed to false.
			if c.transcriptionReadyCached() {
				t.Fatal("transcriptionReadyCached = true, want false")
			}

			// ExtensionGrant: fails closed — hides every sensitive document, keeps non-sensitive visible.
			e := kbEng(t, c)
			if e.Model != nil {
				t.Fatalf("engine.Model = %#v, want nil when Models collaborator is absent/nil", e.Model)
			}
			if e.TranscriptionReady() {
				t.Fatal("engine.TranscriptionReady() = true, want false")
			}
			if h, m := e.DayRecapClock(); h != -1 || m != -1 {
				t.Fatalf("engine.DayRecapClock() = (%d, %d), want (-1, -1)", h, m)
			}

			now := time.Now().UTC().Truncate(time.Second)
			if _, err := e.PutUserDoc(kb.DocWrite{
				ID: "secret-health", Title: "Health", Body: "Private HRV", Category: "health",
			}, now); err != nil {
				t.Fatal(err)
			}
			if _, err := e.PutUserDoc(kb.DocWrite{
				ID: "secret-flag", Title: "Private", Body: "Personal note", Sensitive: true,
			}, now); err != nil {
				t.Fatal(err)
			}
			if _, err := e.PutUserDoc(kb.DocWrite{
				ID: "public-doc", Title: "Public", Body: "Open notes", Category: "notes",
			}, now); err != nil {
				t.Fatal(err)
			}

			// Direct grant helper fails closed.
			grant := c.extensionGrant(ctx, "any-ext")
			if !kbDocHiddenForGrant(grant, true, "") || !kbDocHiddenForGrant(grant, false, "health") {
				t.Fatal("nil extension grant failed to hide sensitive documents")
			}
			if kbDocHiddenForGrant(grant, false, "notes") {
				t.Fatal("nil extension grant unexpectedly hid non-sensitive document")
			}

			// RPC read path hides sensitive docs and allows non-sensitive docs.
			extCtx := assistantwire.WithEntriesReader(ctx, "any-ext")
			for _, id := range []string{"secret-health", "secret-flag"} {
				_, ok, err := c.Request(extCtx, assistantwire.MethodKBGet, json.RawMessage(`{"kind":"docs","id":"`+id+`"}`))
				if !ok || err == nil {
					t.Fatalf("RPC kb.get(%s) under nil ExtensionGrant = (ok=%v, err=%v), want hidden error", id, ok, err)
				}
			}
			if _, ok, err := c.Request(extCtx, assistantwire.MethodKBGet, json.RawMessage(`{"kind":"docs","id":"public-doc"}`)); !ok || err != nil {
				t.Fatalf("RPC kb.get(public-doc) = (ok=%v, err=%v), want visible", ok, err)
			}

			// HTTP read path hides sensitive docs from extension callers.
			for _, id := range []string{"secret-health", "secret-flag"} {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/kb/docs/"+id, nil)
				req.Header.Set(assistantwire.RoleHeader, roleExtension)
				req.Header.Set(assistantwire.ExtensionHeader, "any-ext")
				rec := httptest.NewRecorder()
				f.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotFound {
					t.Fatalf("HTTP GET %s under nil ExtensionGrant = %d, want 404", id, rec.Code)
				}
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/kb/docs/public-doc", nil)
			req.Header.Set(assistantwire.RoleHeader, roleExtension)
			req.Header.Set(assistantwire.ExtensionHeader, "any-ext")
			rec := httptest.NewRecorder()
			f.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP GET public-doc under nil ExtensionGrant = %d, want 200", rec.Code)
			}
		})
	}
}

// TestWiredOptionsCollaborators verifies that every collaborator wired through Options is invoked directly.
func TestWiredOptionsCollaborators(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub()
	client := ai.New(ai.Config{})
	modeler := &stubPurposeModeler{client: client}
	clocker := &stubEveningClocker{hour: 22, minute: 15}
	at := time.Date(2027, 1, 2, 10, 5, 0, 0, time.UTC)
	inbox := &stubInboxLookup{
		items: []ChatInboxItem{
			NewChatInboxItem(
				assistantwire.KBChatInboxItem{ID: "item-1", Title: "Follow up"},
				[]InboxSaid{NewInboxSaid("Alice", "hello world", at, at)},
			),
		},
	}

	c := newComponent(t, f, nil, Options{
		Dir:                  t.TempDir(),
		Models:               func() PurposeModeler { return modeler },
		InboxChats:           func() ChatInboxLookup { return inbox },
		EveningClockProvider: func() EveningClocker { return clocker },
		TranscriptionReady:   func() bool { return true },
		ExtensionGrant: func(_ context.Context, ext string) DocGrant {
			if ext == "health-ext" {
				return docGrant{categories: []string{"health"}}
			}
			return nil
		},
	})

	if got := c.kbModel("kb.compress"); got != client {
		t.Fatalf("kbModel = %#v, want wired client", got)
	}
	if len(modeler.called) != 1 || modeler.called[0] != "kb.compress" {
		t.Fatalf("modeler.called = %v, want [kb.compress]", modeler.called)
	}

	recent := "## 2027-01-02\n- 10:05 Alice: hello world\n"
	items := c.kbChatInbox(ctx, &kb.Chat{ID: "c1", Source: "lark"}, recent, time.UTC)
	if len(items) != 1 || items[0].ID != "item-1" || len(items[0].Messages) != 1 {
		t.Fatalf("kbChatInbox = %+v, want 1 item with 1 matched message", items)
	}

	if h, m := c.eveningClock(); h != 22 || m != 15 || !clocker.sawDeadline {
		t.Fatalf("eveningClock = (%d, %d), sawDeadline=%v; want (22, 15), true", h, m, clocker.sawDeadline)
	}
	if !c.transcriptionReadyCached() {
		t.Fatal("transcriptionReadyCached = false, want true")
	}
	if g := c.extensionGrant(ctx, "health-ext"); g == nil || g.Hides(true, "health") || !g.Hides(true, "finance") {
		t.Fatalf("wired ExtensionGrant unexpected behavior: %#v", g)
	}
}
