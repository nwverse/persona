package aside

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	openPattern    = "POST /api/v1/assistant/conversations/{id}/aside"
	promotePattern = "POST /api/v1/assistant/conversations/{id}/aside/promote"
)

type toggleOriginsStore struct {
	mu      sync.Mutex
	inner   *platformtest.MemStore
	readErr error
	saveErr error
}

func (s *toggleOriginsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	err := s.readErr
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	return s.inner.Setting(ctx, key, out)
}

func (s *toggleOriginsStore) PutSetting(ctx context.Context, key string, value any) error {
	s.mu.Lock()
	err := s.saveErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.inner.PutSetting(ctx, key, value)
}

type fakeOriginsHost struct {
	store origins.Store
	same  func(a, b string) bool
}

func (h fakeOriginsHost) OriginStore() origins.Store              { return h.store }
func (h fakeOriginsHost) Logf(string, ...any)                     {}
func (h fakeOriginsHost) SameMachine(a, b string) bool            { return h.same(a, b) }
func (h fakeOriginsHost) AssistantRow(proto.Session) bool         { return true }
func (h fakeOriginsHost) SideStarting(string) bool                { return false }
func (h fakeOriginsHost) MainConversation(context.Context) string { return "" }
func (h fakeOriginsHost) TitledBy(string) string                  { return "" }
func (h fakeOriginsHost) FirstMessage(context.Context, string, string) (string, bool, bool) {
	return "", false, false
}
func (h fakeOriginsHost) Evidence(context.Context) origins.Evidence { return origins.Evidence{} }
func (h fakeOriginsHost) Backfilled(context.Context, []origins.InboxConversation) {
}

type fakeNodeAnnouncer struct {
	mu        sync.Mutex
	announced bool
}

func (a *fakeNodeAnnouncer) NodeAnnounced(_, capability string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.announced && capability == nodeproto.AssistantAside
}

func (a *fakeNodeAnnouncer) set(v bool) {
	a.mu.Lock()
	a.announced = v
	a.mu.Unlock()
}

// fakeHost is the side chats' Host on a platformtest.FakeBase, paired with real meetingbook.Port, origins.Book, and a
// fake NodeAnnouncer wired through WithCollaborators.
type fakeHost struct {
	*platformtest.FakeBase

	mu           sync.Mutex
	originStore  *toggleOriginsStore
	originsBook  *origins.Book
	guestPort    *meetingbook.Port
	announcer    *fakeNodeAnnouncer
	publishSoons int
	guests       map[string]bool
	visitors     map[string]bool // in a private-chat visitor's tree, or whose cannot be told
	machine      string          // DirectionMachine's answer
	started      []assistantwire.StartParams
}

var _ Host = (*fakeHost)(nil)

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: "en"})
	same := func(a, b string) bool { return a != "" && a == b }

	originStore := &toggleOriginsStore{inner: &platformtest.MemStore{}}
	book := origins.NewBook(fakeOriginsHost{store: originStore, same: same})
	ctx := t.Context()
	_, _ = book.Note(ctx, "inbox1", origins.New("box", conversationhistory.OriginInbox, ""))
	_, _ = book.Note(ctx, "task1", origins.New("box", conversationhistory.OriginTask, ""))
	_, _ = book.Note(ctx, "side1", origins.New("box", conversationhistory.OriginAside, "main1"))

	guestSvc := meetingbook.New(meetingbook.NewDeps(&platformtest.MemStore{}, time.Now, func(m string) string { return m }, same, func(error) {}))
	gp := meetingbook.NewPort(func() *meetingsessionapp.Service { return guestSvc }, func() []string { return []string{"meeting_tool"} })
	if err := gp.GuestSetRoom(ctx, "box", "room", "rec-1"); err != nil {
		t.Fatalf("seed room: %v", err)
	}

	h := &fakeHost{
		FakeBase:    base,
		originStore: originStore,
		originsBook: book,
		guestPort:   &gp,
		announcer:   &fakeNodeAnnouncer{announced: true},
		guests:      map[string]bool{"guest": true},
		visitors:    map[string]bool{"visitor": true, "unsure": true},
		machine:     "box",
	}
	h.SetSessions("box",
		proto.Session{SessionID: "main1", Assistant: true, Title: " Main chat ", Space: "health"},
		proto.Session{SessionID: "plain", Title: "an Agent"},
		proto.Session{SessionID: "old", Assistant: true, Archived: true},
		proto.Session{SessionID: "background", Assistant: true},
		proto.Session{SessionID: "room", Assistant: true},
		proto.Session{SessionID: "guest", Assistant: true},
		proto.Session{SessionID: "visitor", Assistant: true},
		proto.Session{SessionID: "unsure", Assistant: true},
		proto.Session{SessionID: "inbox1", Assistant: true},
		proto.Session{SessionID: "task1", Assistant: true},
		proto.Session{SessionID: "side1", Assistant: true})
	return h
}

func (h *fakeHost) newComponent() *Component {
	return New(h, WithCollaborators(
		func() *meetingbook.Port { return h.guestPort },
		func() *origins.Book {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.originsBook
		},
		func(a, b string) bool { return a != "" && a == b },
		func() {
			h.mu.Lock()
			h.publishSoons++
			h.mu.Unlock()
		},
		func() NodeAnnouncer { return h.announcer },
	))
}

func (h *fakeHost) setUnreadable(unreadable bool) {
	h.originStore.mu.Lock()
	if unreadable {
		h.originStore.readErr = errors.New("origins store unreadable")
	} else {
		h.originStore.readErr = nil
	}
	h.originStore.mu.Unlock()
	// Reset the in-memory book so the next read exercises the store.
	h.mu.Lock()
	h.originsBook = origins.NewBook(fakeOriginsHost{
		store: h.originStore,
		same:  func(a, b string) bool { return a != "" && a == b },
	})
	h.mu.Unlock()
}

func (h *fakeHost) setPromoteErr(err error) {
	h.originStore.mu.Lock()
	h.originStore.saveErr = err
	h.originStore.mu.Unlock()
}

func (h *fakeHost) originCount(t *testing.T) int {
	t.Helper()
	h.mu.Lock()
	book := h.originsBook
	h.mu.Unlock()
	all, ok := book.All(t.Context())
	if !ok {
		t.Fatal("origins unreadable when counting")
	}
	return len(all)
}

func (h *fakeHost) DirectionMachine(context.Context, string) string { return h.machine }

func (h *fakeHost) GuestOrVisitor(_ context.Context, _, id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.guests[id] || h.visitors[id], nil
}

func (h *fakeHost) IsBackground(_ context.Context, id string) bool { return id == "background" }

func (h *fakeHost) Start(_ context.Context, p assistantwire.StartParams) (proto.Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.started = append(h.started, p)
	return proto.Session{MachineID: p.MachineID, SessionID: "new1"}, nil
}

// call is one node call the fake answered.
type call struct {
	machine, method string
	params          map[string]any
}

// answerNode answers the node calls with fn and keeps each, in order.
func answerNode(h *fakeHost, fn func(method string, params map[string]any) (any, error)) func() []call {
	var mu sync.Mutex
	var calls []call
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		calls = append(calls, call{target, method, p})
		mu.Unlock()
		return fn(method, p)
	})
	return func() []call {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func TestAsideTitleSkipsQuotedContext(t *testing.T) {
	if got := asideTitle("> [Example chat](/s/box/chat?at=reply)\n>\n> A selected passage.\n\nWhy was this chosen?"); got != "Why was this chosen?" {
		t.Fatalf("title came from the quote: %q", got)
	}
	if got := asideTitle("  one\n two  " + strings.Repeat("x", 50)); got != "one two "+strings.Repeat("x", 32)+"…" {
		t.Fatalf("title not on one line and cut at %d runes: %q", asideTitleCap, got)
	}
}

// Both routes are served, and a device that may not do everything reaches neither the node nor the origins.
func TestRoutesRefuseAScopedDevice(t *testing.T) {
	h := newFakeHost(t)
	calls := answerNode(h, func(string, map[string]any) (any, error) { return nil, nil })
	h.newComponent().Routes()
	if got := h.Patterns(); !slices.Equal(got, []string{promotePattern, openPattern}) {
		t.Fatalf("routes %v", got)
	}
	for _, pattern := range []string{openPattern, promotePattern} {
		r := httptest.NewRequest(http.MethodPost, strings.Replace(strings.TrimPrefix(pattern, "POST "), "{id}", "main1", 1),
			strings.NewReader(`{"text":"hi"}`))
		r.SetPathValue("id", "main1")
		r.Header.Set(assistantwire.RoleHeader, "extension")
		w := httptest.NewRecorder()
		h.Route(pattern)(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s for a scoped device: %d %s", pattern, w.Code, w.Body.String())
		}
	}
	if len(calls()) != 0 || h.originCount(t) != 3 {
		t.Fatalf("a refused request reached the node (%v) or the origins (%d)", calls(), h.originCount(t))
	}
}

// A side chat is refused before anything is noted or asked of the node: no question, one too long, a conversation that
// cannot have one (a private-chat visitor's among them, or one whose tree cannot be told), origins that cannot be read, a node that does not announce side chats; a node that refuses too.
func TestOpenRefusals(t *testing.T) {
	ctx := t.Context()
	h := newFakeHost(t)
	calls := answerNode(h, func(string, map[string]any) (any, error) {
		return nil, &rpc.Error{Code: "aside_unsupported", Message: "no side chats here"}
	})
	c := h.newComponent()
	refused := func(id, text string, status int, code string) {
		t.Helper()
		_, err := c.openAside(ctx, "box", id, asideRequest{Text: text}, "en")
		if gotStatus, gotCode := SideChatRefusal(err); gotStatus != status || gotCode != code {
			t.Fatalf("%s %q: %d %s (%v), want %d %s", id, text, gotStatus, gotCode, err, status, code)
		}
	}
	refused("main1", " \n ", http.StatusBadRequest, "aside_text_required")
	refused("main1", strings.Repeat("é", asideTextCap+1), http.StatusBadRequest, "aside_text_too_long")
	for _, id := range []string{"", "nope", "plain", "old", "background", "room", "guest", "visitor", "unsure", "inbox1", "task1", "side1"} {
		refused(id, "hi", http.StatusConflict, "aside_unsupported")
	}
	h.setUnreadable(true)
	if _, err := c.openAside(ctx, "box", "main1", asideRequest{Text: "hi"}, "en"); err == nil || !strings.Contains(err.Error(), "origins") {
		t.Fatalf("unreadable origins: %v", err)
	} else if status, _ := SideChatRefusal(err); status != 0 {
		t.Fatalf("unreadable origins went out as a refusal: %d", status)
	}
	h.setUnreadable(false)
	h.announcer.set(false)
	refused("main1", "hi", http.StatusConflict, "aside_unsupported")
	if got := calls(); len(got) != 0 || h.originCount(t) != 3 {
		t.Fatalf("a refusal asked the node (%v) or noted an origin (%d)", got, h.originCount(t))
	}
	c.AnnounceSideChats(func(machine string) bool { return machine == "box" })
	refused("main1", "hi", http.StatusConflict, "aside_unsupported") // the node's own refusal
	if got := calls(); len(got) != 1 || got[0].method != DeviceAssistantAside {
		t.Fatalf("node calls %v", got)
	}
}

// A copy: the origin is noted before the node is asked, and the question goes in as the copy's first message behind
// the side chat's note. The conversation's own machine is the one its direction names.
func TestOpenACopy(t *testing.T) {
	h := newFakeHost(t)
	c := h.newComponent()
	var notedFirst bool
	calls := answerNode(h, func(method string, p map[string]any) (any, error) {
		if method != DeviceAssistantAside {
			return nil, nil
		}
		id, _ := p["new_session_id"].(string)
		parent, side, _, _ := c.asideParent(context.Background(), "box", id)
		notedFirst = side && parent == "main1"
		return map[string]any{"session_id": id, "mid_turn": true}, nil
	})
	c.Routes()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside",
		strings.NewReader(`{"text":"> quoted\n\nWhat did the release Agent say?","client_msg_id":"c1"}`))
	r.SetPathValue("id", "main1")
	w := httptest.NewRecorder()
	h.Route(openPattern)(w, r)
	var res asideResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != http.StatusOK || err != nil || res.SessionID == "" || res.SendError != "" {
		t.Fatalf("open: %d %s", w.Code, w.Body.String())
	}
	got := calls()
	if len(got) != 2 || !notedFirst {
		t.Fatalf("calls %v, origin noted first %v", got, notedFirst)
	}
	h.mu.Lock()
	publishSoons := h.publishSoons
	h.mu.Unlock()
	if publishSoons != 1 {
		t.Fatalf("publishSoons = %d, want 1", publishSoons)
	}
	ask, send := got[0], got[1]
	if ask.machine != "box" || ask.params["session_id"] != "main1" || ask.params["new_session_id"] != res.SessionID ||
		ask.params["title"] != "What did the release Agent say?" {
		t.Fatalf("asked %+v", ask)
	}
	text, _ := send.params["text"].(string)
	if send.method != assistantwire.DeviceAssistantSend || send.params["session_id"] != res.SessionID ||
		send.params["client_msg_id"] != "c1" || !strings.Contains(text, "Main chat") ||
		!strings.HasSuffix(text, "What did the release Agent say?") {
		t.Fatalf("first message %+v", send)
	}
}

// A copy whose first message is not delivered still opens: the error goes back beside the side chat.
func TestOpenACopyWhoseSendFails(t *testing.T) {
	h := newFakeHost(t)
	c := h.newComponent()
	answerNode(h, func(method string, p map[string]any) (any, error) {
		if method == DeviceAssistantAside {
			return map[string]any{"session_id": "picked"}, nil // a node that picked its own id
		}
		return nil, errors.New("the node went away")
	})
	res, err := c.openAside(t.Context(), "box", "main1", asideRequest{Text: "hi"}, "en")
	if err != nil || res.SessionID != "picked" || !strings.Contains(res.SendError, "went away") {
		t.Fatalf("open: %+v %v", res, err)
	}
	if parent, side, _, _ := c.asideParent(t.Context(), "box", "picked"); !side || parent != "main1" {
		t.Fatalf("the node's own id was not noted as a side chat of main1: %q %v", parent, side)
	}
}

// No copy (a Codex conversation): a new conversation on what the source runs on, told its record, linked to the
// conversation the node names.
func TestOpenWithoutACopy(t *testing.T) {
	h := newFakeHost(t)
	calls := answerNode(h, func(method string, _ map[string]any) (any, error) {
		if method == DeviceAssistantAside {
			return map[string]any{"record": "the record of main1", "launcher": "codex", "model": "m", "cwd": "/w",
				"permission_mode": "plan", "effort": "high", "config_dir": "/c", "parent": "thread1"}, nil
		}
		return nil, nil
	})
	res, err := h.newComponent().openAside(t.Context(), "box", "main1", asideRequest{Text: "hi", ClientMsgID: "c2"}, "ja")
	if err != nil || res.SessionID != "new1" {
		t.Fatalf("open: %+v %v", res, err)
	}
	if len(h.started) != 1 {
		t.Fatalf("starts %+v", h.started)
	}
	p := h.started[0]
	if p.MachineID != "box" || p.Space != "health" || p.Cwd != "/w" || p.Launcher != "codex" || p.Model != "m" ||
		p.PermissionMode != "plan" || p.Effort != "high" || p.ConfigDir != "/c" || p.Origin != conversationhistory.OriginAside ||
		p.OriginRef != "main1" || p.ClientMsgID != "c2" || !strings.Contains(p.Text, "the record of main1") {
		t.Fatalf("start %+v", p)
	}
	got := calls()
	if len(got) != 2 || got[1].method != DeviceAssistantAsideLink || got[1].params["session_id"] != "new1" ||
		got[1].params["side_of"] != "thread1" || got[1].params["source_id"] != nil {
		t.Fatalf("calls %v", got)
	}
}

func TestOpenWithoutACopyForwardsSourceIDForSwitchedParent(t *testing.T) {
	h := newFakeHost(t)
	calls := answerNode(h, func(method string, _ map[string]any) (any, error) {
		if method == DeviceAssistantAside {
			return map[string]any{"record": "record", "launcher": "agy", "cwd": "/w", "parent": "main1", "source": "agy-seg-2"}, nil
		}
		return nil, nil
	})
	res, err := h.newComponent().openAside(t.Context(), "box", "main1", asideRequest{Text: "hi"}, "en")
	if err != nil || res.SessionID != "new1" {
		t.Fatalf("open: %+v %v", res, err)
	}
	got := calls()
	if len(got) != 2 || got[1].method != DeviceAssistantAsideLink || got[1].params["session_id"] != "new1" ||
		got[1].params["side_of"] != "main1" || got[1].params["source_id"] != "agy-seg-2" {
		t.Fatalf("calls %v, want side_of=main1 source_id=agy-seg-2", got)
	}
}

func TestOpenWithFirstTurnImages(t *testing.T) {
	img := proto.Image{Mime: "image/png", Data: "iVBORw0KGgo="}

	t.Run("forked copy forwards images with text and image-only uses localized title", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			body      string
			wantTitle string
			wantText  string
		}{
			{
				name:      "text_and_image",
				body:      `{"text":"Explain this chart","lang":"en","client_msg_id":"c-img-1","images":[{"mime":"image/png","data":"iVBORw0KGgo="}]}`,
				wantTitle: "Explain this chart",
				wantText:  "Explain this chart",
			},
			{
				name:      "image_only",
				body:      `{"text":"","lang":"zh-Hans","client_msg_id":"c-img-2","images":[{"mime":"image/png","data":"iVBORw0KGgo="}]}`,
				wantTitle: i18n.T("zh-Hans", "assistant-aside.image_title"),
				wantText:  "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newFakeHost(t)
				calls := answerNode(h, func(method string, p map[string]any) (any, error) {
					if method == DeviceAssistantAside {
						return map[string]any{"session_id": p["new_session_id"]}, nil
					}
					return nil, nil
				})
				h.newComponent().Routes()
				r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside", strings.NewReader(tc.body))
				r.SetPathValue("id", "main1")
				w := httptest.NewRecorder()
				h.Route(openPattern)(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("open: %d %s", w.Code, w.Body.String())
				}
				got := calls()
				if len(got) != 2 {
					t.Fatalf("calls %v", got)
				}
				if got[0].params["title"] != tc.wantTitle {
					t.Fatalf("title = %v, want %q", got[0].params["title"], tc.wantTitle)
				}
				send := got[1]
				if send.method != assistantwire.DeviceAssistantSend {
					t.Fatalf("second call = %+v, want %s", send, assistantwire.DeviceAssistantSend)
				}
				rawImages, _ := json.Marshal(send.params["images"])
				var sentImages []proto.Image
				if err := json.Unmarshal(rawImages, &sentImages); err != nil || len(sentImages) != 1 || sentImages[0] != img {
					t.Fatalf("sent images = %v (%v), want [%+v]", send.params["images"], err, img)
				}
				text, _ := send.params["text"].(string)
				if tc.wantText == "" {
					if !strings.HasSuffix(text, "</persona-context>") {
						t.Fatalf("image-only prompt should end after </persona-context>, got %q", text)
					}
				} else if !strings.HasSuffix(text, tc.wantText) {
					t.Fatalf("prompt should end with %q, got %q", tc.wantText, text)
				}
			})
		}
	})

	t.Run("record fallback forwards images to Start", func(t *testing.T) {
		h := newFakeHost(t)
		answerNode(h, func(method string, _ map[string]any) (any, error) {
			if method == DeviceAssistantAside {
				return map[string]any{"record": "the record of main1", "launcher": "codex", "model": "m", "cwd": "/w", "parent": "thread1"}, nil
			}
			return nil, nil
		})
		res, err := h.newComponent().openAside(t.Context(), "box", "main1", asideRequest{Images: []proto.Image{img}, ClientMsgID: "c-rec"}, "en")
		if err != nil || res.SessionID != "new1" {
			t.Fatalf("open: %+v %v", res, err)
		}
		if len(h.started) != 1 || len(h.started[0].Images) != 1 || h.started[0].Images[0] != img {
			t.Fatalf("started = %+v, want image %+v", h.started, img)
		}
		if !strings.HasSuffix(h.started[0].Text, "</persona-context>") {
			t.Fatalf("image-only start prompt should end after </persona-context>, got %q", h.started[0].Text)
		}
	})

	t.Run("accepts bodies over 1 MiB and enforces image count limit", func(t *testing.T) {
		h := newFakeHost(t)
		answerNode(h, func(method string, p map[string]any) (any, error) {
			if method == DeviceAssistantAside {
				return map[string]any{"session_id": p["new_session_id"]}, nil
			}
			return nil, nil
		})
		h.newComponent().Routes()

		// >1 MiB image payload succeeds under proto.MessageBodyLimit (32 MiB).
		largeBody, _ := json.Marshal(asideRequest{
			Text:   "large image",
			Images: []proto.Image{{Mime: "image/png", Data: strings.Repeat("A", (1<<20)+1024)}},
		})
		rLarge := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside", strings.NewReader(string(largeBody)))
		rLarge.SetPathValue("id", "main1")
		wLarge := httptest.NewRecorder()
		h.Route(openPattern)(wLarge, rLarge)
		if wLarge.Code != http.StatusOK {
			t.Fatalf("large image body: %d %s", wLarge.Code, wLarge.Body.String())
		}

		// More than ImagesPerMessage returns 413 images_over_limit.
		tooMany := make([]proto.Image, proto.ImagesPerMessage+1)
		for i := range tooMany {
			tooMany[i] = img
		}
		overBody, _ := json.Marshal(asideRequest{Images: tooMany})
		rOver := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside", strings.NewReader(string(overBody)))
		rOver.SetPathValue("id", "main1")
		wOver := httptest.NewRecorder()
		h.Route(openPattern)(wOver, rOver)
		var errBody map[string]any
		_ = json.Unmarshal(wOver.Body.Bytes(), &errBody)
		if wOver.Code != http.StatusRequestEntityTooLarge || errBody["code"] != proto.CodeImagesOverLimit {
			t.Fatalf("over limit: %d %s, want 413 %s", wOver.Code, wOver.Body.String(), proto.CodeImagesOverLimit)
		}
	})
}

// Promotion: only a side question the book knows reaches the node; the node must answer for the same conversation;
// the book is changed only after the node promoted it, and Publish runs once the save succeeds.
func TestPromote(t *testing.T) {
	h := newFakeHost(t)
	c := h.newComponent()
	answer := "side1"
	calls := answerNode(h, func(_ string, p map[string]any) (any, error) {
		return map[string]string{"session_id": answer}, nil
	})
	c.Routes()
	promote := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side1/aside/promote", nil)
		r.SetPathValue("id", "side1")
		w := httptest.NewRecorder()
		h.Route(promotePattern)(w, r)
		return w
	}
	h.setUnreadable(true)
	if w := promote(); w.Code != http.StatusConflict || len(calls()) != 0 {
		t.Fatalf("unreadable origins: %d %s, %d node calls", w.Code, w.Body.String(), len(calls()))
	}
	h.setUnreadable(false)
	answer = "other"
	if w := promote(); w.Code != http.StatusConflict || h.Publishes() != 0 {
		t.Fatalf("another conversation promoted: %d %s publishes=%d", w.Code, w.Body.String(), h.Publishes())
	}
	h.mu.Lock()
	h.visitors["side1"], answer = true, "side1" // a side chat of a visitor's conversation, or of one whose tree cannot be told
	h.mu.Unlock()
	if w := promote(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "aside_unsupported") || h.Publishes() != 0 {
		t.Fatalf("a visitor's side chat promoted: %d %s publishes=%d", w.Code, w.Body.String(), h.Publishes())
	}
	h.mu.Lock()
	delete(h.visitors, "side1")
	h.mu.Unlock()
	h.setPromoteErr(errors.New("the origins could not be saved"))
	if w := promote(); w.Code == http.StatusOK || h.Publishes() != 0 {
		t.Fatalf("a failed save was acknowledged: %s publishes=%d", w.Body.String(), h.Publishes())
	}
	if kind, ok := c.originOf(t.Context(), "side1"); !ok || kind != conversationhistory.OriginAside {
		t.Fatalf("failed promote mutated origin: %q %v", kind, ok)
	}
	h.setPromoteErr(nil)
	w := promote()
	var out map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || out["session_id"] != "side1" {
		t.Fatalf("promotion: %d %s", w.Code, w.Body.String())
	}
	if kind, ok := c.originOf(t.Context(), "side1"); !ok || kind != conversationhistory.OriginUser {
		t.Fatalf("promoted origin = %q %v, want %q true", kind, ok, conversationhistory.OriginUser)
	}
	if h.Publishes() != 1 {
		t.Fatalf("publishes = %d, want 1", h.Publishes())
	}
	if got := calls(); got[len(got)-1].method != "assistant.aside_promote" || got[len(got)-1].params["session_id"] != "side1" {
		t.Fatalf("node calls %v", got)
	}
}
