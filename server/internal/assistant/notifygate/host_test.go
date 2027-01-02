package notifygate

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The card sources and run lead the tests hand to New, as the root hands card_layers.go's and fleet_push.go's.
const (
	testScheduledCard  = "test_scheduled"
	testOwnerAskedCard = "test_owner_asked"
	testRunLead        = 30 * time.Second
)

// fakeHost is the gate's Host for its tests: the platform's fake base, a schedule on no store, and what the root
// answers set field by field. It records each conversation whose space the gate asked for, in order.
type fakeHost struct {
	*platformtest.FakeBase
	sched     *schedule.Component
	schedOnly *scheduleOnly
	quiet     Quiet // the Service's low-distraction switch, as the root hands it to New

	mu            sync.Mutex
	tracks        []fakeTrack       // the registry's tracks
	spaces        map[string]string // session -> the space it runs in ("" the assistant's own)
	spaceUnknown  map[string]bool   // sessions whose space cannot be told
	spacesAsked   []string          // the sessions ConversationSpace was asked for, in order
	attention     assistantwire.Attention
	inbox         map[string]bool // session -> opened for the Inbox's AI twin
	originsUnread bool
	main          string
	supervisor    string
	watching      map[string]bool   // session -> running an owner-created external watch's wake
	taskOrigins   map[string]string // session -> the task it was opened for
	quotes        Quotes
}

var _ Host = (*fakeHost)(nil)

func newFakeHost(t *testing.T) *fakeHost {
	sh := &scheduleOnly{items: map[string][]proto.Item{}}
	return &fakeHost{
		FakeBase:     platformtest.NewBase(t),
		sched:        schedule.New(sh),
		schedOnly:    sh,
		spaces:       map[string]string{},
		spaceUnknown: map[string]bool{},
		inbox:        map[string]bool{},
		watching:     map[string]bool{},
		taskOrigins:  map[string]string{},
	}
}

func (h *fakeHost) gate() *Component {
	return New(
		h, &h.quiet, testScheduledCard, testOwnerAskedCard, testRunLead,
		WithCollaborators(&h.quotes, func() *schedule.Component { return h.sched }, h.originsBook),
	)
}

func (h *fakeHost) originsBook() *origins.Book {
	h.mu.Lock()
	unread := h.originsUnread
	entries := map[string]map[string]any{}
	for id, isInbox := range h.inbox {
		if isInbox {
			entries[id] = map[string]any{"origin": conversationhistory.OriginInbox}
		}
	}
	for id, ref := range h.taskOrigins {
		if ref != "" {
			entries[id] = map[string]any{"origin": conversationhistory.OriginTask, "ref": ref}
		}
	}
	h.mu.Unlock()
	return origins.NewBook(fakeOriginsHost{unread: unread, entries: entries})
}

type fakeOriginsHost struct {
	origins.Host
	unread  bool
	entries map[string]map[string]any
}

func (h fakeOriginsHost) OriginStore() origins.Store {
	return fakeOriginsStore{unread: h.unread, entries: h.entries}
}
func (fakeOriginsHost) Logf(string, ...any)          {}
func (fakeOriginsHost) SameMachine(a, b string) bool { return a == b }

type fakeOriginsStore struct {
	unread  bool
	entries map[string]map[string]any
}

func (s fakeOriginsStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if s.unread {
		return false, errors.New("origins unavailable")
	}
	if key != origins.Key || len(s.entries) == 0 {
		return false, nil
	}
	raw, err := json.Marshal(s.entries)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

func (fakeOriginsStore) PutSetting(context.Context, string, any) error { return nil }

// fakeTrack is a registered track: its slug, whether it is archived, and its push_cap.
type fakeTrack struct {
	slug     string
	archived bool
	pushCap  string
}

func (t fakeTrack) Slug() string   { return t.slug }
func (t fakeTrack) Archived() bool { return t.archived }
func (t fakeTrack) Config() assistantwire.TrackKindConfig {
	return assistantwire.TrackKindConfig{Attention: assistantwire.TrackAttention{PushCap: t.pushCap}}
}

// track registers a track of that push_cap, and conversation session in it.
func (h *fakeHost) track(slug, pushCap string, archived bool, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tracks = append(h.tracks, fakeTrack{slug: slug, archived: archived, pushCap: pushCap})
	h.spaces[session] = slug
}

// asked are the sessions ConversationSpace was asked for so far, and forgets them.
func (h *fakeHost) asked() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.spacesAsked
	h.spacesAsked = nil
	return out
}

func (h *fakeHost) AttentionNow(context.Context) assistantwire.Attention {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.attention
}

func (h *fakeHost) ConversationSpace(_ context.Context, id string) (space string, known bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.spacesAsked = append(h.spacesAsked, id)
	return h.spaces[id], !h.spaceUnknown[id]
}

func (h *fakeHost) MainAndSupervisor(context.Context) (main, supervisor string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.main, h.supervisor
}

func (h *fakeHost) OwnerSubscribedExternalWatch(_ context.Context, _, session string, _ time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.watching[session]
}

func (h *fakeHost) consume(token string) { h.gate().useQuote(context.Background(), token, time.Now()) }

func (h *fakeHost) Tracks(context.Context) []Track {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Track, len(h.tracks))
	for i, t := range h.tracks {
		out[i] = t
	}
	return out
}

// scheduleOnly is the schedule's Host for the gate's tests: no store, so the schedule reads as its default routines,
// which a test replaces. The gate reads only the schedule's tasks, live rounds, runs and last-turn items; any other
// method the embedded nil Host would answer panics.
type scheduleOnly struct {
	schedule.Host
	mu    sync.Mutex
	items map[string][]proto.Item
}

func (*scheduleOnly) Store() platform.Store { return nil }

func (*scheduleOnly) Lang(context.Context) i18n.Lang { return i18n.En }

func (h *scheduleOnly) Call(_ context.Context, machine, method string, params, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return errors.New("unexpected scheduleOnly call: " + method)
	}
	p, _ := params.(map[string]any)
	session, _ := p["session_id"].(string)
	h.mu.Lock()
	items, ok := h.items[machine+"/"+session]
	cloned := append([]proto.Item(nil), items...)
	h.mu.Unlock()
	if !ok {
		return errors.New("no items for " + machine + "/" + session)
	}
	raw, err := json.Marshal(map[string]any{"items": cloned})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// setBriefingTurn makes session on machine a verified scheduled briefing's own first turn at at, whose prompt
// names the task label. An empty label disables the briefing turn.
func (h *fakeHost) setBriefingTurn(machine, session string, at time.Time, label string, enabled bool) {
	task := schedule.Task{
		ID: briefingTestTaskID, Title: label, Repeat: schedule.RepeatDaily, Enabled: true,
		EveryRunNotice: true, RunMachineID: machine, RunSessionID: session,
	}
	task.NoticeGrant = task.NoticeBasis()
	h.setBriefingTurnTask(machine, session, at, task, enabled)
}

func (h *fakeHost) setBriefingTurnTask(machine, session string, at time.Time, task schedule.Task, enabled bool) {
	h.schedOnly.mu.Lock()
	key := machine + "/" + session
	if !enabled {
		delete(h.schedOnly.items, key)
		h.schedOnly.mu.Unlock()
		h.sched.EndRound(machine, session, task.ID)
		return
	}
	h.schedOnly.items[key] = []proto.Item{{
		Seq: 1, Role: "user", Kind: proto.KindText, Text: "scheduled briefing prompt",
		Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: task.Label()}, TS: at,
	}}
	h.schedOnly.mu.Unlock()
	h.sched.NoteRound(machine, session, task.ID, "", at, task)
}

const briefingTestTaskID = "rt_briefing"

// setTasks replaces the schedule's tasks and runs.
func (h *fakeHost) setTasks(t *testing.T, tasks []schedule.Task, runs []schedule.ScheduleRun) {
	t.Helper()
	sc, err := h.sched.LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sc.Tasks, sc.Runs = tasks, runs
	sc.Mu.Unlock()
}

// TestNilCollaboratorsFailClosed verifies that omitting WithCollaborators, passing nil Option/quiet/quotes, or wiring
// nil-returning schedule/origins getters never panics and fails closed on every authorization boundary.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	const quote = "tell me when the build is ready"

	cases := []struct {
		name  string
		quiet *Quiet
		opts  []Option
	}{
		{name: "no_options", quiet: &Quiet{}},
		{name: "nil_quiet_and_nil_option", quiet: nil, opts: []Option{nil}},
		{
			name:  "explicit_nil_collaborators",
			quiet: nil,
			opts:  []Option{WithCollaborators(nil, nil, nil)},
		},
		{
			name:  "getters_return_nil",
			quiet: &Quiet{},
			opts: []Option{WithCollaborators(
				nil,
				func() *schedule.Component { return nil },
				func() *origins.Book { return nil },
			)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			h.main, h.supervisor = "main-chat", "bg-sup"
			h.inbox["twin-chat"] = true
			h.taskOrigins["fresh-chat"] = "rt_fresh"
			h.setTasks(t, []schedule.Task{
				{ID: "rt_lunch", Title: "Lunch", Repeat: schedule.RepeatDaily, Enabled: true, RunMachineID: "box", RunSessionID: "lunch-chat"},
				{ID: "rt_fresh", Title: "Fresh", Repeat: schedule.RepeatDaily, Enabled: true},
			}, nil)
			h.setBriefingTurn("box", "briefing-chat", now, "Morning briefing", true)
			h.HandleCalls(func(context.Context, string, string, any) (any, error) {
				return map[string]any{"items": []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: quote, TS: now}}}, nil
			})

			g := New(h, tc.quiet, testScheduledCard, testOwnerAskedCard, testRunLead, tc.opts...)

			// QuietModeOn with nil or non-nil quiet never panics and follows Hello/AttentionNow.
			if g.QuietModeOn(ctx) {
				t.Fatal("QuietModeOn = true with default hello/attention, want false")
			}

			// Nil origins fails closed: inbox=(false, false), taskOrigin="", while supervisor check still works via Host.
			if inbox, known := g.inboxOrigin(ctx, "box", "twin-chat"); inbox || known {
				t.Fatalf("inboxOrigin = (%v, %v), want (false, false)", inbox, known)
			}
			if got := g.taskOrigin("box", "fresh-chat"); got != "" {
				t.Fatalf("taskOrigin = %q, want empty", got)
			}
			if g.IsInternalScheduleCaller(ctx, "box", "twin-chat") {
				t.Fatal("IsInternalScheduleCaller(twin-chat) = true with nil origins, want false")
			}
			if !g.IsInternalScheduleCaller(ctx, "box", "bg-sup") {
				t.Fatal("IsInternalScheduleCaller(bg-sup) = false, want true via MainAndSupervisor")
			}

			// Nil schedule fails closed: no owner-subscribed scheduled task and no scheduled briefing.
			if _, ok := g.OwnerSubscribedTask(ctx, "box", "lunch-chat", now); ok {
				t.Fatal("OwnerSubscribedTask(lunch-chat) = true with nil schedule, want false")
			}
			if d := g.Classify(ctx, "box", "briefing-chat", assistantwire.LevelP0, "", "notify_user", now); d.GateClass != assistantwire.PushGateSilent || d.ScheduledBriefing || d.HeldReason != assistantwire.PushHeldDecisionGate {
				t.Fatalf("Classify(briefing-chat) = %+v, want held silent without ScheduledBriefing", d)
			}

			// Nil quotes fails closed: matching owner quote is never reserved, consumed, or allowed to ring.
			if d := g.Reserving().Classify(ctx, "box", "user-chat", "", quote, "notify_user", now); d.GateClass != assistantwire.PushGateSilent || d.HeldReason != assistantwire.PushHeldDecisionGateQuoteUnverified || d.Quote != nil || d.ConsumeQuoteKey != "" {
				t.Fatalf("Classify(owner_quote) with nil quotes = %+v, want held quote_unverified with nil reservation", d)
			}
			if allow, held, d := g.Reserving().EvaluatePhoneNotify(ctx, "box", "user-chat", "", "", quote, now); allow || held != assistantwire.PushHeldDecisionGateQuoteUnverified || d.Quote != nil {
				t.Fatalf("EvaluatePhoneNotify(owner_quote) with nil quotes = (%v, %q, %+v), want held quote_unverified", allow, held, d)
			}
			// Direct takeQuote/useQuote/Reservation calls on nil quotes never panic.
			if g.takeQuote(ctx, "tok", now) {
				t.Fatal("takeQuote = true with nil quotes, want false")
			}
			g.useQuote(ctx, "tok", now)
			res := &Reservation{c: g, token: "tok"}
			res.Use(ctx)
			res.Release()
		})
	}
}

// TestDirectCollaboratorWiringEquivalence verifies that WithCollaborators directly drives Quotes, Schedule, and
// Origins (both Inbox and Task origins with machine filtering), and that isMain derives identically from MainAndSupervisor.
func TestDirectCollaboratorWiringEquivalence(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	h := newFakeHost(t)
	h.main, h.supervisor = "main-chat", "bg-sup"
	h.setTasks(t, []schedule.Task{
		{ID: "rt_fresh", Title: "Fresh", Repeat: schedule.RepeatDaily, Enabled: true},
	}, nil)

	// Build an origins.Book with explicit machine-pinned task and inbox records to verify exact machine matching.
	book := origins.NewBook(fakeOriginsHost{
		entries: map[string]map[string]any{
			"twin-box":  {"machine_id": "box", "origin": conversationhistory.OriginInbox},
			"task-box":  {"machine_id": "box", "origin": conversationhistory.OriginTask, "ref": "rt_fresh"},
			"task-any":  {"machine_id": "", "origin": conversationhistory.OriginTask, "ref": "rt_fresh"},
			"user-chat": {"machine_id": "box", "origin": conversationhistory.OriginUser},
		},
	})
	var quotes Quotes
	g := New(
		h, &h.quiet, testScheduledCard, testOwnerAskedCard, testRunLead,
		WithCollaborators(&quotes, func() *schedule.Component { return h.sched }, func() *origins.Book { return book }),
	)

	// Inbox origin: matches machine "box", not "other".
	if !g.IsInternalScheduleCaller(ctx, "box", "twin-box") {
		t.Fatal("IsInternalScheduleCaller(box, twin-box) = false, want true")
	}
	if g.IsInternalScheduleCaller(ctx, "other", "twin-box") {
		t.Fatal("IsInternalScheduleCaller(other, twin-box) = true, want false for mismatched machine")
	}

	// Task origin: matches machine "box", empty machine, or machine-less origin; rejects mismatched machine.
	for _, tc := range []struct {
		machine, session string
		want             assistantwire.PushGateClass
	}{
		{"box", "task-box", assistantwire.PushGateSubscribed},
		{"", "task-box", assistantwire.PushGateSubscribed},
		{"other", "task-box", assistantwire.PushGateSilent},
		{"other", "task-any", assistantwire.PushGateSubscribed},
		{"box", "user-chat", assistantwire.PushGateSilent},
	} {
		if d := g.Classify(ctx, tc.machine, tc.session, "", "", "notify_user", now); d.GateClass != tc.want {
			t.Errorf("Classify(%q, %q) = %q, want %q", tc.machine, tc.session, d.GateClass, tc.want)
		}
	}

	// isMain derives from MainAndSupervisor: true only for non-empty main id.
	if !g.isMain(ctx, "main-chat") || g.isMain(ctx, "bg-sup") || g.isMain(ctx, "") {
		t.Fatalf("isMain mismatch: main=%v sup=%v empty=%v", g.isMain(ctx, "main-chat"), g.isMain(ctx, "bg-sup"), g.isMain(ctx, ""))
	}

	// Quotes collaborator is used directly: reserving holds and second call sees quote_used until Release.
	const quote = "notify me when tests finish"
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return map[string]any{"items": []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: quote, TS: now}}}, nil
	})
	d1 := g.Reserving().Classify(ctx, "box", "user-chat", "", quote, "notify_user", now)
	if d1.GateClass != assistantwire.PushGateSubscribed || d1.Quote == nil {
		t.Fatalf("first quoted Classify = %+v, want subscribed with reservation", d1)
	}
	d2 := g.Reserving().Classify(ctx, "box", "user-chat", "", quote, "notify_user", now)
	if d2.GateClass != assistantwire.PushGateSilent || d2.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
		t.Fatalf("second quoted Classify while reserved = %+v, want quote_used", d2)
	}
	d1.Quote.Release()
	d3 := g.Reserving().Classify(ctx, "box", "user-chat", "", quote, "notify_user", now)
	if d3.GateClass != assistantwire.PushGateSubscribed || d3.Quote == nil {
		t.Fatalf("quoted Classify after Release = %+v, want subscribed", d3)
	}
	d3.Quote.Use(ctx)
	d3.Quote.Release()
	d4 := g.Reserving().Classify(ctx, "box", "user-chat", "", quote, "notify_user", now)
	if d4.GateClass != assistantwire.PushGateSilent || d4.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
		t.Fatalf("quoted Classify after Use = %+v, want quote_used", d4)
	}
}
