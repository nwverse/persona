package aside

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{name: "all omitted", opt: nil},
		{
			name: "all nil getters",
			opt: WithCollaborators(
				func() *meetingbook.Port { return nil },
				func() *origins.Book { return nil },
				nil,
				nil,
				func() NodeAnnouncer { return nil },
			),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			calls := answerNode(h, func(string, map[string]any) (any, error) {
				t.Fatal("nil collaborators must fail closed before reaching the node")
				return nil, nil
			})
			c := New(h, tc.opt)

			// isRoom fails closed (true -> ineligible) so a side chat never opens on an unverified meeting room.
			if !c.isRoom("main1") {
				t.Fatal("isRoom must fail closed as true when guestBook is unavailable")
			}

			// originOf fails closed with ok=false.
			if kind, ok := c.originOf(ctx, "main1"); ok || kind != "" {
				t.Fatalf("originOf = (%q, %v), want (\"\", false)", kind, ok)
			}

			// asideParent fails closed with known=false for non-empty ids (empty id remains not-a-side, known=true).
			if parent, side, known, recorded := c.asideParent(ctx, "box", "side1"); parent != "" || side || known || recorded {
				t.Fatalf("asideParent(side1) = (%q, %v, %v, %v), want (\"\", false, false, false)", parent, side, known, recorded)
			}
			if parent, side, known, recorded := c.asideParent(ctx, "box", ""); parent != "" || side || !known || recorded {
				t.Fatalf("asideParent(\"\") = (%q, %v, %v, %v), want (\"\", false, true, false)", parent, side, known, recorded)
			}

			// originSet must not panic when origins or publishSoon are nil.
			c.originSet(ctx, "box", "side-new", conversationhistory.OriginAside, "main1", "")

			// promoteAsideOrigin fails closed with a non-nil error and never publishes.
			if err := c.promoteAsideOrigin(ctx, "box", "side1"); err == nil {
				t.Fatal("promoteAsideOrigin must fail closed with a non-nil error")
			}
			if h.Publishes() != 0 {
				t.Fatalf("publishes = %d, want 0", h.Publishes())
			}

			// nodeAnnounced and asideNodeReady fail closed as false.
			if c.nodeAnnounced("box") || c.asideNodeReady("box") {
				t.Fatal("nodeAnnounced/asideNodeReady must fail closed as false")
			}

			// End-to-end openAside fails closed before touching the node.
			if _, err := c.openAside(ctx, "box", "main1", asideRequest{Text: "hi"}, "en"); err == nil {
				t.Fatal("openAside must fail closed when collaborators are unavailable")
			} else if status, code := SideChatRefusal(err); status != http.StatusConflict || code != "aside_unsupported" {
				t.Fatalf("openAside refusal = (%d, %q, %v), want (409, aside_unsupported)", status, code, err)
			}

			// End-to-end promote route fails closed with 409 before touching the node.
			c.Routes()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side1/aside/promote", nil)
			r.SetPathValue("id", "side1")
			w := httptest.NewRecorder()
			h.Route(promotePattern)(w, r)
			if w.Code != http.StatusConflict {
				t.Fatalf("promote with nil origins = %d %s, want 409", w.Code, w.Body.String())
			}
			if len(calls()) != 0 {
				t.Fatalf("unexpected node calls: %v", calls())
			}
		})
	}

	t.Run("partial nil origins fails openAside with unread origins error", func(t *testing.T) {
		h := newFakeHost(t)
		c := New(h, WithCollaborators(
			func() *meetingbook.Port { return h.guestPort },
			func() *origins.Book { return nil },
			nil,
			nil,
			func() NodeAnnouncer { return h.announcer },
		))
		if _, err := c.openAside(ctx, "box", "main1", asideRequest{Text: "hi"}, "en"); err == nil {
			t.Fatal("openAside must error when origins book is nil")
		} else if status, _ := SideChatRefusal(err); status != 0 {
			t.Fatalf("unreadable origins should not be classified as refusal: %d (%v)", status, err)
		}
	})

	t.Run("appLang falls back to embedded platform.Base.Lang", func(t *testing.T) {
		h := newFakeHost(t)
		h.SetHello(assistantwire.Hello{Locale: "ja"})
		c := New(h)
		if got := c.appLang(ctx, ""); got != i18n.Ja {
			t.Fatalf("appLang(\"\") = %q, want %q", got, i18n.Ja)
		}
		if got := c.appLang(ctx, "en"); got != i18n.En {
			t.Fatalf("appLang(\"en\") = %q, want %q", got, i18n.En)
		}
	})
}
