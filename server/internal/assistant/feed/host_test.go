package feed

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the feed's Host in its tests: the platform's fake, and the spaces, to-dos, plans, kept feed, pending
// cards and cards' store a test gives it. What it is not given it does not have: no space hidden, no to-do judged, no
// feed kept, no card pending, no store.
type fakeHost struct {
	*platformtest.FakeBase
	hiddenSpaces    map[string]bool   // the spaces extensions may not see
	hiddenTodos     map[string]bool   // the to-dos judged, true for hidden
	hiddenCalls     [][]string        // ids asked through TodosHidden
	titles          map[string]string // to-do → its title
	todosErr        error             // the to-dos cannot be read
	openTodos       map[string]bool   // the to-dos in memory and not done
	noted           map[string]string // conversation → its noted space
	spaces          map[string]string // conversation → its space as ConversationSpace tells it
	machines        map[string]string // conversation → its machine
	assistantRows   map[string]bool   // the sessions a computer lists as the assistant's
	kept            []assistantwire.FeedItem
	plans           map[string]keptPlan
	shown           []string // the conversations Shown was asked for, in order
	pending         []proto.Interaction
	interactions    InteractionStore  // the cards' store; nil: the manager keeps none
	fleetNames      map[string]string // an id → the id of the computer the fleet names by it
	sessionReads    []string          // the machines whose sessions were read, in order
	routineSessions map[string]string // routine id → conversation id
	scheduleFailed  bool              // simulate schedule read failure (RoutineSessions returns ok=false)
}

// keptPlan is a plan of the feed kept without a database: its last change and whether it is open.
type keptPlan struct {
	at   time.Time
	open bool
}

var (
	_ Host                = (*fakeHost)(nil)
	_ ExtensionVisibility = (*fakeHost)(nil)
)

func (h *fakeHost) component() *Component {
	c := New(h, WithCollaborators(h, nil, nil, nil, nil, nil, nil))
	c.hooks = testHooks{
		assistantRow: func(row proto.Session) (bool, bool) {
			return h.assistantRows[row.SessionID], false
		},
		logicalRowSpace: func(context.Context, proto.Session) (string, bool, bool) {
			return "", false, false
		},
		archivedFeed: func(_ context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
			h.shown = append(h.shown, conversation)
			return items
		},
		keptFeed: func(conversation string, w Window) ([]assistantwire.FeedItem, map[string]bool) {
			var items []assistantwire.FeedItem
			var openPlans map[string]bool
			if w.cursor == nil {
				openPlans = map[string]bool{}
			}
			for _, it := range h.kept {
				if it.Conversation != conversation {
					continue
				}
				var at *time.Time
				p, ok := h.plans[it.Ref]
				if ok {
					at = &p.at
				}
				if w.keep(it, at, ok && p.open, openPlans) {
					items = append(items, it)
				}
			}
			return items, openPlans
		},
		routineSessions: func(context.Context) (map[string]string, bool) {
			if h.scheduleFailed {
				return nil, false
			}
			if h.routineSessions == nil {
				return map[string]string{}, true
			}
			return h.routineSessions, true
		},
	}
	return c
}

func (h *fakeHost) ConversationMachine(_ context.Context, sid, machine string) string {
	if m, ok := h.machines[sid]; ok {
		return m
	}
	return machine
}

func (h *fakeHost) ConversationSpace(_ context.Context, id string, notedOnly bool) (string, bool) {
	if notedOnly {
		sp, ok := h.noted[id]
		return sp, ok
	}
	sp, ok := h.spaces[id]
	return sp, ok
}

func (h *fakeHost) said(texts []string) [][]string {
	return taskview.Said(texts, maps.All(h.titles))
}

func (h *fakeHost) EnsureTodosLoaded(context.Context) error { return h.todosErr }

func (h *fakeHost) ExtensionHides(_ context.Context, space string) bool { return h.hiddenSpaces[space] }

func (h *fakeHost) ExtensionHidesConversation(_ context.Context, c proto.Session) bool {
	return h.hiddenSpaces["category:"+c.SessionID]
}

func (h *fakeHost) InteractionStore(machine string) (InteractionStore, string) {
	if id, ok := h.fleetNames[machine]; ok {
		machine = id
	}
	return h.interactions, machine
}

func (h *fakeHost) LaterTodos(context.Context) (map[string]string, bool) {
	return map[string]string{}, true
}

func (h *fakeHost) MachineAllowed(context.Context, string, string) bool { return true }

func (h *fakeHost) PendingInteractions() []proto.Interaction { return h.pending }

func (h *fakeHost) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	h.sessionReads = append(h.sessionReads, machine)
	return h.FakeBase.Sessions(ctx, machine)
}

func (h *fakeHost) SessionTodos(map[[2]string]bool) map[[2]string][]string {
	return map[[2]string][]string{}
}

func (h *fakeHost) PresentItem(_ context.Context, item assistantwire.FeedItem) assistantwire.FeedItem {
	return item
}

func (h *fakeHost) Todo(id string) (kept, open bool) { return h.openTodos[id], h.openTodos[id] }

func (h *fakeHost) TodosHidden(_ context.Context, ids []string) map[string]bool {
	h.hiddenCalls = append(h.hiddenCalls, slices.Clone(ids))
	out := map[string]bool{}
	for _, id := range ids {
		if hidden, judged := h.hiddenTodos[id]; judged {
			out[id] = hidden
		}
	}
	return out
}

// The component is made from a Host alone and reads the feed through the Host's store: a store that cannot page the
// feed is an error for a page, and one that cannot read the open cards leaves a bounded read's page as it is.
func TestNewTakesNoService(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	c := h.component()
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	ctx, now := context.Background(), time.Now()
	if _, _, err := c.Page(ctx, "conv", now.Add(-time.Hour), "", now, nil, false); err == nil {
		t.Fatal("a page from a store that cannot page the feed: no error")
	}
	page := []assistantwire.FeedItem{{ID: "a", Conversation: "conv", At: now}}
	got, err := c.OpenFeed(ctx, "conv", now.Add(-time.Hour), nil, page)
	if err != nil || !slices.Equal(ids(got), []string{"a"}) {
		t.Fatalf("open cards from a store that cannot read them: %v, %v; want the page as it is", ids(got), err)
	}
	if len(h.shown) != 0 {
		t.Fatalf("Shown asked for %v without a card read", h.shown)
	}
}

// Nil collaborators must fail closed without panicking so an unwired or partially wired Component can never
// leak hidden spaces, conversations, to-dos, interaction cards, or routine-scoped briefs to extensions.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	h := memoryHost(t)
	h.spaces = map[string]string{"conv-shown": "", "listed": ""}
	h.machines = map[string]string{"listed": "mac"}
	h.SetSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "listed", Assistant: true, Cwd: "/work/a"},
		proto.Session{MachineID: "mac", SessionID: "s1", Cwd: "/work/a"},
	)
	h.hiddenTodos = map[string]bool{"shown": false}
	h.titles = map[string]string{"shown": "Plan a trip"}
	h.pending = []proto.Interaction{
		asked("ix-1", "mac", "s1", "/work/a", 1),
	}
	h.interactions = &cardStore{recs: []db.InteractionRecord{
		{Interaction: asked("ix-1", "mac", "s1", "/work/a", 1), Status: "resolved"},
	}}

	for name, c := range map[string]*Component{
		"no options": New(h),
		"nil collaborators": New(h, WithCollaborators(
			nil,
			func() *logicalhistory.Component { return nil },
			func() *schedule.Component { return nil },
			nil,
			nil,
			nil,
			nil,
		)),
	} {
		t.Run(name, func(t *testing.T) {
			if !c.extensionHides(ctx, "") {
				t.Fatal("extensionHides must fail closed (true) when visibility is nil")
			}
			if !c.extensionHidesConversation(ctx, proto.Session{SessionID: "listed", Assistant: true}) {
				t.Fatal("extensionHidesConversation must fail closed (true) when visibility is nil")
			}
			if got := c.todosHidden(ctx, []string{"shown"}); len(got) != 0 {
				t.Fatalf("todosHidden = %v, want empty unjudged map when visibility is nil", got)
			}
			if got := c.ExtensionViewConversations(ctx, []proto.Session{{SessionID: "listed", Assistant: true}}); len(got) != 0 {
				t.Fatalf("ExtensionViewConversations = %+v, want empty when visibility is nil", got)
			}
			if !c.HiddenFromExtension(ctx, "listed") {
				t.Fatal("HiddenFromExtension must fail closed (true) when visibility/logicalHistory are nil")
			}
			if !c.ExtensionHidesInteraction(ctx, db.InteractionRecord{Interaction: asked("ix-1", "mac", "s1", "/work/a", 1)}) {
				t.Fatal("ExtensionHidesInteraction must fail closed (true) when visibility is nil")
			}
			if code, body := history(t, c, url.Values{}, map[string]string{assistantwire.RoleHeader: roleExtension}); code != http.StatusOK || body != "{\"interactions\":[]}\n" {
				t.Fatalf("extension history with nil visibility = %d %q, want empty list", code, body)
			}
			if got, err := c.TextTold(h.said)(ctx, assistantwire.ExtensionText{Text: "Plan a trip"}); err != nil || got.Told {
				t.Fatalf("TextTold with nil visibility = %+v (%v), want Told=false", got, err)
			}
			if c.isAssistantRow(proto.Session{SessionID: "listed", Assistant: true}) {
				t.Fatal("isAssistantRow must fail closed (false) when unwired")
			}
			assistant, offline := c.assistantRow(proto.Session{SessionID: "listed", Assistant: true})
			if assistant || offline {
				t.Fatalf("assistantRow without isAssistantRow = (%v, %v), want (false, false)", assistant, offline)
			}
			if sp, known, off := c.logicalRowSpace(ctx, proto.Session{SessionID: "listed", Assistant: true}); sp != "" || known || !off {
				t.Fatalf("logicalRowSpace without logicalHistory = (%q, %v, %v), want (\"\", false, true)", sp, known, off)
			}
			sampleItems := []assistantwire.FeedItem{card("archived-1", feedNotice, "", at, map[string]string{"text": "historical branch"})}
			if got := c.archivedFeed(ctx, "conv-shown", sampleItems); len(got) != 0 {
				t.Fatalf("archivedFeed without logicalHistory = %v, want empty (fail closed)", ids(got))
			}
			if got := c.shown(ctx, "conv-shown", sampleItems); len(got) != 0 {
				t.Fatalf("shown without logicalHistory = %v, want empty (fail closed)", ids(got))
			}
			if sessions, ok := c.routineSessions(ctx); ok || len(sessions) != 0 {
				t.Fatalf("routineSessions without schedule = (%v, %v), want (empty, false)", sessions, ok)
			}
			items := []assistantwire.FeedItem{
				card("i-shown", feedTask, "shown", at, nil),
				card("b-routine", modapi.FeedKindBrief, "routine-1", at, ExtBriefBody{Title: "Routine brief"}),
			}
			plans := map[string]*testPlan{"p1": plan([2]string{"shown", "/work/a"})}
			out, shownPlans, cardShown := ExtensionFeed(c, ctx, items, plans, planTasks, h.said)
			if len(out) != 0 || len(shownPlans) != 0 || cardShown(assistantwire.TaskCard{TodoID: "shown"}) {
				t.Fatalf("ExtensionFeed with nil collaborators leaked items=%v plans=%v", ids(out), shownPlans)
			}
		})
	}

	// Visibility and isAssistantRow wired, but logicalHistory and schedule nil: logical placeholder space,
	// archived-branch filtering, early assistant-row shortcut, and routine-scoped briefs must all fail closed.
	t.Run("nil logicalHistory and schedule with visibility wired", func(t *testing.T) {
		allowAssistant := func(proto.Session) bool { return true }
		c := New(h, WithCollaborators(h, nil, nil, nil, nil, allowAssistant, nil))
		assistant, offline := c.assistantRow(proto.Session{SessionID: "listed", Assistant: true})
		if assistant || !offline {
			t.Fatalf("assistantRow with isAssistantRow wired and nil logicalHistory = (%v, %v), want (false, true)", assistant, offline)
		}
		if got := c.archivedFeed(ctx, "conv-shown", []assistantwire.FeedItem{card("h1", feedNotice, "", at, nil)}); len(got) != 0 {
			t.Fatalf("archivedFeed with nil logicalHistory leaked %v", ids(got))
		}
		// Listed assistant row cannot use the early allow shortcut when logicalHistory is nil, and unknown space stays hidden.
		hNoSpace := memoryHost(t)
		hNoSpace.machines = map[string]string{"listed": "mac"}
		hNoSpace.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "listed", Assistant: true, Cwd: "/work/a"})
		cNoSpace := New(hNoSpace, WithCollaborators(hNoSpace, nil, nil, nil, nil, allowAssistant, nil))
		if !cNoSpace.HiddenFromExtension(ctx, "listed") {
			t.Fatal("HiddenFromExtension must not take early assistant-row allow shortcut when logicalHistory is nil")
		}
		// Brief with routine ref must fail closed when schedule is nil; confirmation source on listed session must fail closed when logicalHistory is nil.
		brief := ExtBriefBody{
			Title: "Brief",
			At:    at,
			Confirmations: modapi.BriefConfirmations{
				Since:        at,
				UserNotified: 1,
				Sources:      []modapi.BriefConfirmationCount{{MachineID: "mac", SessionID: "s1", UserNotified: 1}},
			},
		}
		items := []assistantwire.FeedItem{
			card("b-routine", modapi.FeedKindBrief, "routine-1", at, ExtBriefBody{Title: "Routine brief"}),
			card("b-general", modapi.FeedKindBrief, "", at.Add(time.Second), brief),
		}
		out, _, _ := ExtensionFeed(c, ctx, items, map[string]*testPlan{}, planTasks, h.said)
		if !slices.Equal(ids(out), []string{"b-general"}) {
			t.Fatalf("items with nil schedule = %v, want only [b-general]", ids(out))
		}
		var got ExtBriefBody
		if err := json.Unmarshal(out[0].Body, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Confirmations.Sources) != 0 || got.Confirmations.UserNotified != 0 {
			t.Fatalf("session source leaked when logicalHistory is nil: %+v", got.Confirmations)
		}
	})
}

// ids is the ids of items, in order.
func ids(items []assistantwire.FeedItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}
