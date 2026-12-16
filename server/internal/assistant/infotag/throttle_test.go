package infotag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callwindow/callwindowtest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// countingModel is the info.tag model of these tests: it counts its calls, keeps the text of each, and answers with
// the categories whose words the text has (finance: bank, invoice, salary; health: doctor, medicine; work: deploy,
// release). fail makes it answer an error.
type countingModel struct {
	mu    sync.Mutex
	texts []string
	fail  bool
}

var modelWords = map[string][]string{
	"finance": {"bank", "invoice", "salary"},
	"health":  {"doctor", "medicine", "pregnant"},
	"work":    {"deploy", "release"},
}

func (m *countingModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	text := ""
	if len(in.Messages) > 0 {
		if json.Unmarshal(in.Messages[0].Content, &text) != nil {
			var blocks []struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(in.Messages[0].Content, &blocks)
			for _, b := range blocks {
				text += b.Text
			}
		}
	}
	m.mu.Lock()
	m.texts = append(m.texts, text)
	fail := m.fail
	m.mu.Unlock()
	if fail {
		http.Error(w, `{"error":{"type":"api_error","message":"qa: model down"}}`, http.StatusInternalServerError)
		return
	}
	cats := []string{}
	for _, cat := range fakeCategories {
		if slices.ContainsFunc(modelWords[cat], func(word string) bool { return strings.Contains(strings.ToLower(text), word) }) {
			cats = append(cats, cat)
		}
	}
	answer, _ := json.Marshal(map[string]any{"categories": cats})
	_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": string(answer)}}})
}

func (m *countingModel) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.texts)
}

func (m *countingModel) lastText() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.texts) == 0 {
		return ""
	}
	return m.texts[len(m.texts)-1]
}

func (m *countingModel) setFail(fail bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = fail
}

const machine = "qa-machine"

// throttled is the tagging on a fake Host with the counting model, a fake clock and transcripts paged as a node pages
// them: conversations c-main (the main space), c-health (the health track, floor health), c-all (a track whose floor
// is every category) and c-bg (the main space, only background turns), all idle assistant conversations on machine.
type throttled struct {
	t     *testing.T
	c     *Component
	h     *fakeHost
	model *countingModel
	clk   *callwindowtest.Clock
	tr    *transcripts
}

func newThrottled(t *testing.T) *throttled { return newThrottledOn(t, nil, nil) }

// newThrottledOn is newThrottled on store st (nil: the fake one), its session.items answered by wrap around the
// transcripts' handler (nil: the handler itself).
func newThrottledOn(t *testing.T, st platform.Store, wrap func(platformtest.CallFunc) platformtest.CallFunc) *throttled {
	t.Helper()
	c, h := newFake(t)
	if st != nil {
		h.SetStore(st)
	}
	model := &countingModel{}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	hello := h.Hello(t.Context())
	hello.Models.AI.BaseURL, hello.Models.AI.APIKey, hello.Models.AI.Model = srv.URL, "fixture-key", "qa-tagger"
	h.SetHello(hello)
	h.mc = models.New(&usageModelsHost{infoCoolModelsHost{base: h.FakeBase}})
	h.spaces["c-all"], h.spaces["c-bg"] = "all", ""
	h.floors["all"] = slices.Clone(fakeCategories)
	tr := newTranscripts(t)
	x := &throttled{t: t, c: c, h: h, model: model, tr: tr}
	x.serve(wrap)
	h.SetSessions(machine,
		proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-health", Space: "health", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-all", Space: "all", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-bg", Assistant: true, Status: proto.StatusIdle})
	x.clk = callwindowtest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	h.waiting.SetClock(x.clk)
	t.Cleanup(h.waiting.Stop)
	return x
}

// usageModelsHost is infoCoolModelsHost on a store that keeps the model calls' usage (Postgres): it writes it at once.
type usageModelsHost struct {
	infoCoolModelsHost
}

func (h *usageModelsHost) StartEventWrite(fn func()) { fn() }
func (h *usageModelsHost) RunCtx() context.Context   { return context.Background() }

// serve answers session.items from x's transcripts, through wrap when there is one.
func (x *throttled) serve(wrap func(platformtest.CallFunc) platformtest.CallFunc) {
	handle := platformtest.CallFunc(x.tr.handle)
	if wrap != nil {
		handle = wrap(handle)
	}
	x.h.HandleCalls(handle)
}

// setThrottle stores the owner's setting.
func (x *throttled) setThrottle(doc string) {
	x.t.Helper()
	if err := x.h.Store().PutSetting(x.t.Context(), ThrottleKey, json.RawMessage(doc)); err != nil {
		x.t.Fatal(err)
	}
}

// owner is a turn the owner started: their words and the reply.
func (x *throttled) owner(ask, reply string) turn { return ownerTurn(ask, reply) }

// auto is a turn Persona's own automation of kind started (proto.Source*).
func (x *throttled) auto(kind, ask, reply string) turn { return autoTurn(kind, ask, reply) }

// ends is what the root does when a turn of sid ends (infoTagTurnEnded, infoTagTurnStart): the turn is in the
// transcript, the conversation waits for it to be tagged, and its tagging starts (debounced). It then waits for a run
// that started to end.
func (x *throttled) ends(sid string, tn turn) {
	x.tr.write(sid, tn)
	x.ended(sid)
}

// ended is the turn end of sid whose items are in its transcript already.
func (x *throttled) ended(sid string) {
	x.h.waiting.Set(sid, true)
	x.c.TurnStart(x.t.Context(), machine, sid)
	x.join(sid)
}

// join waits for the tagging of sid under way, if one is; it never tags anything itself.
func (x *throttled) join(sid string) {
	x.h.waiting.Resolve(x.t.Context(), sid, time.Minute, func(context.Context) bool { return false })
}

// advance moves the clock, letting the timers that come due start their taggings, and waits for them.
func (x *throttled) advance(d time.Duration, sids ...string) {
	x.clk.Advance(d)
	for _, sid := range sids {
		x.join(sid)
	}
}

// send is what a send to sid carries, as the root's putConversationCategories decides it: a waiting turn is tagged on
// the spot within the send's budget, and the categories are unknown when that is not settled or they cannot be read.
func (x *throttled) send(sid string) (cats []string, unknown bool) {
	budget := 3 * time.Second
	settled := x.h.waiting.Resolve(x.t.Context(), sid, budget, x.c.Latest(machine, sid, budget))
	cats, _, ok := x.c.CategoryState(x.t.Context(), sid)
	if !ok || !settled {
		return nil, true
	}
	return cats, false
}

// known is whether a use of sid as a whole (an extension reading it, a recall elsewhere, memory) takes its categories
// as known, as the root's conversationUse decides it.
func (x *throttled) known(sid string) bool {
	_, _, ok := x.c.CategoryState(x.t.Context(), sid)
	return ok && !x.h.waiting.Has(sid)
}

func (x *throttled) categories(sid string) []string {
	cats, _, _ := x.c.CategoryState(x.t.Context(), sid)
	return cats
}

func (x *throttled) expectCalls(want int, what string) {
	x.t.Helper()
	if got := x.model.calls(); got != want {
		x.t.Fatalf("%s: %d model calls, want %d", what, got, want)
	}
}

// With skip_background on, background turns (supervision, Persona's notice) ask no model when they end; they are held
// back, and the conversation waits for every use until a tagging covers them: a send tags them on the spot, so it
// carries what they hold. Background turns alone get one merged call once the first has waited the background window.
// A follow-up, the continuation of a cut turn and an Inbox notice are no background turns; with skip_background off
// (the default) a background turn is tagged at its end like any other.
func TestHeldBackgroundTurnsWaitForEveryUse(t *testing.T) {
	x := newThrottled(t)
	x.setThrottle(`{"skip_background":true}`)
	x.ends("c-main", x.owner("Plan the week.", "Here is the plan."))
	x.expectCalls(1, "the owner's turn")

	x.advance(time.Minute)
	x.ends("c-main", x.auto(proto.SourceSupervision, "Task report: the release is out.", "Noted."))
	x.advance(time.Minute)
	x.ends("c-main", x.auto(proto.SourceNotice, "Task done: the bank invoice is paid.", "Good."))
	x.expectCalls(1, "two background turns")
	if x.known("c-main") || !x.h.waiting.Has("c-main") {
		t.Fatal("a conversation with held background turns was taken as known")
	}
	if _, tagged, _ := x.c.CategoryState(t.Context(), "c-main"); !tagged {
		t.Fatal("the owner's turn left the conversation untagged")
	}
	cats, unknown := x.send("c-main")
	x.expectCalls(2, "the send")
	if unknown || !slices.Equal(cats, []string{"finance", "work"}) || !x.known("c-main") {
		t.Fatalf("a send after held turns carries %q (unknown %v), want what they hold", cats, unknown)
	}
	if text := x.model.lastText(); !strings.Contains(text, "release is out") || !strings.Contains(text, "bank invoice") ||
		strings.Contains(text, "Plan the week") {
		t.Fatalf("the send's call covers the wrong turns:\n%s", text)
	}

	// Background turns alone: one call when the first has waited ten minutes, and none before.
	for range 3 {
		x.ends("c-bg", x.auto(proto.SourceSupervision, "Round: tasks are on track.", "OK."))
		x.advance(3*time.Minute, "c-bg")
	}
	x.expectCalls(2, "nine minutes of background turns")
	x.advance(time.Minute, "c-bg")
	x.expectCalls(3, "the background window's end")
	if !x.known("c-bg") || strings.Count(x.model.lastText(), "Round: tasks are on track.") != 3 {
		t.Fatalf("the backstop call: known %v, text %q", x.known("c-bg"), x.model.lastText())
	}

	for i, kind := range []string{proto.SourceFollowup, proto.SourceAutoContinue} {
		x.ends("c-bg", x.auto(kind, "Daily check-in.", "Nothing new."))
		x.expectCalls(4+i, kind+" turn")
	}
	x.ends("c-bg", turn{kind: proto.SourceNotice, title: "Inbox", ask: "Mail from the clinic.", reply: "Filed."})
	x.expectCalls(6, "an Inbox notice")

	x.setThrottle(`{"skip_background":false}`)
	x.ends("c-bg", x.auto(proto.SourceSupervision, "Round: one task waits.", "OK."))
	x.expectCalls(7, "a background turn with skip_background off")
}

// A tagging that could add nothing asks no model: a track whose defaults are every category, or a conversation that
// carries every category but the ones the user took away (which only the user adds back). The track's defaults become
// the conversation's own, so they stay when the track's defaults shrink. A single sensitive default (the health
// track) does not cover the other categories, so it is tagged.
func TestCoveredConversationsAskNoModel(t *testing.T) {
	x := newThrottled(t)
	x.ends("c-all", x.owner("My salary and my doctor.", "Noted."))
	x.expectCalls(0, "a track whose defaults are every category")
	if _, tagged, _ := x.c.CategoryState(t.Context(), "c-all"); !tagged || !x.known("c-all") {
		t.Fatal("a covered conversation was not marked tagged")
	}
	x.h.floors["all"] = nil // the owner shrank the track's defaults
	if got := x.categories("c-all"); !slices.Equal(got, fakeCategories) {
		t.Fatalf("after the track's defaults shrank: %q", got)
	}

	ctx := t.Context()
	if err := x.c.tagConversation(ctx, "c-main", []string{"finance", "health", "work"}, ByModel, ""); err != nil {
		t.Fatal(err)
	}
	if err := x.h.store.RemoveInfoCategories(ctx, db.InfoCategoryConversation, "c-main", []string{"work"}); err != nil {
		t.Fatal(err)
	}
	x.ends("c-main", x.owner("Deploy the release.", "Done."))
	x.expectCalls(0, "every category tagged or taken away by the user")
	if got := x.categories("c-main"); !slices.Equal(got, []string{"finance", "health"}) {
		t.Fatalf("the user's removal did not hold: %q", got)
	}

	x.ends("c-health", x.owner("My bank called.", "OK."))
	x.expectCalls(1, "the health track (one sensitive default)")
	if got := x.categories("c-health"); !slices.Equal(got, []string{"finance", "health"}) {
		t.Fatalf("health track: %q, want finance found besides its floor", got)
	}
}

// Short small talk is tagged like any turn: a short turn can still carry a category, so no length or phrase list can
// show that skipping it never drops one.
func TestShortSmallTalkIsStillTagged(t *testing.T) {
	x := newThrottled(t)
	x.ends("c-main", x.owner("ok thanks", "You're welcome."))
	x.ends("c-main", x.owner("I'm pregnant", "Congratulations!"))
	x.expectCalls(2, "two short turns")
	if got := x.categories("c-main"); !slices.Equal(got, []string{"health"}) {
		t.Fatalf("a short turn's category was lost: %q", got)
	}
}

// With a debounce window, the first turn after a quiet window is tagged at once; the turns that end inside the window
// share one call when it ends, which covers every one of them and none already tagged.
func TestDebounceMergesTurnsIntoOneCall(t *testing.T) {
	x := newThrottled(t)
	x.setThrottle(`{"debounce_seconds":30}`)
	x.ends("c-main", x.owner("Plan the week.", "Done."))
	x.expectCalls(1, "the first turn")
	x.advance(5 * time.Second)
	x.ends("c-main", x.owner("Pay the invoice.", "Paid."))
	x.advance(5 * time.Second)
	x.ends("c-main", x.owner("Call the doctor.", "Called."))
	x.expectCalls(1, "two turns inside the window")
	if x.known("c-main") {
		t.Fatal("turns waiting in the window were taken as known")
	}
	x.advance(20*time.Second, "c-main")
	x.expectCalls(2, "the window's end")
	text := x.model.lastText()
	if !strings.Contains(text, "Pay the invoice.") || !strings.Contains(text, "Call the doctor.") || strings.Contains(text, "Plan the week.") {
		t.Fatalf("the merged call covers the wrong turns:\n%s", text)
	}
	if got := x.categories("c-main"); !slices.Equal(got, []string{"finance", "health"}) || !x.known("c-main") {
		t.Fatalf("after the merged call: %q, known %v", got, x.known("c-main"))
	}
}

// A turn that ends while the next one already runs (a message the owner queued) is not tagged then; the next turn's
// end tags both in one call. Nothing has to be switched on for that.
func TestTurnsEndingWhileTheNextRunsShareACall(t *testing.T) {
	x := newThrottled(t)
	x.ends("c-main", x.owner("Plan the week.", "Done."))
	x.h.SetSessions(machine, proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusWorking})
	x.ends("c-main", x.owner("Pay the invoice.", "Paid."))
	x.expectCalls(1, "a turn that ended while the next runs")
	x.h.SetSessions(machine, proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusIdle})
	x.ends("c-main", x.owner("Call the doctor.", "Called."))
	x.expectCalls(2, "the queued turn's end")
	if text := x.model.lastText(); !strings.Contains(text, "Pay the invoice.") || !strings.Contains(text, "Call the doctor.") {
		t.Fatalf("one call does not cover both turns:\n%s", text)
	}
	if got := x.categories("c-main"); !slices.Equal(got, []string{"finance", "health"}) {
		t.Fatalf("categories: %q", got)
	}
}

// A merged call only adds: what it does not find stays, and what the user took away stays away.
func TestMergedCallsNeverShrinkCategories(t *testing.T) {
	x := newThrottled(t)
	x.setThrottle(`{"debounce_seconds":30}`)
	ctx := t.Context()
	if err := x.c.tagConversation(ctx, "c-main", []string{"finance", "work"}, ByModel, ""); err != nil {
		t.Fatal(err)
	}
	if err := x.h.store.RemoveInfoCategories(ctx, db.InfoCategoryConversation, "c-main", []string{"work"}); err != nil {
		t.Fatal(err)
	}
	x.ends("c-main", x.owner("Hello.", "Hi."))
	x.advance(time.Second)
	x.ends("c-main", x.owner("Nice weather.", "Indeed."))
	x.advance(time.Minute, "c-main")
	x.expectCalls(2, "two general turns")
	if got := x.categories("c-main"); !slices.Equal(got, []string{"finance"}) {
		t.Fatalf("a call that found nothing changed the categories: %q", got)
	}
	x.ends("c-main", x.owner("Deploy the release, see the doctor.", "OK."))
	x.advance(time.Minute, "c-main")
	if got := x.categories("c-main"); !slices.Equal(got, []string{"finance", "health"}) {
		t.Fatalf("after a call that found work and health: %q, want finance kept, health added, work still taken away", got)
	}
}

// While a turn waits to be tagged, in a debounce window, held back as a background turn or neither, every use treats
// it as today's untagged turn: a use of the conversation as a whole does not take its categories as known, and a send
// tags it on the spot or carries categories_unknown. categories_unknown is how the manager tells the node it does not
// know (node/categories_env.go): the node leaves PERSONA_CATEGORIES out of the process's environment, which a command
// takes as sensitive, and a process started with known categories is restarted or refuses the message as a stricter
// change. So each waiting turn is compared, outcome by outcome, with a turn tagged at its end as before (nothing on)
// that is still untagged because that tagging failed.
func TestPendingTurnsAreAsConservativeAsUntaggedOnes(t *testing.T) {
	type outcome struct {
		knownWhileWaiting bool
		sendUnknown       bool
		sendCats          []string
	}
	run := func(t *testing.T, doc string, second turn, modelUp bool) outcome {
		x := newThrottled(t)
		x.setThrottle(doc)
		x.ends("c-main", x.owner("Plan the week.", "Done."))
		x.advance(5 * time.Second)
		x.model.setFail(true) // today's untagged turn: its tagging at the end failed
		x.ends("c-main", second)
		x.model.setFail(!modelUp)
		var o outcome
		o.knownWhileWaiting = x.known("c-main")
		o.sendCats, o.sendUnknown = x.send("c-main")
		return o
	}
	for _, second := range []turn{ownerTurn("Pay the bank invoice.", "Paid."), autoTurn(proto.SourceNotice, "Task done: the bank invoice is paid.", "Good.")} {
		for _, modelUp := range []bool{false, true} {
			today := run(t, `{}`, second, modelUp)
			for _, doc := range []string{`{"debounce_seconds":30}`, `{"skip_background":true}`, `{"skip_background":true,"debounce_seconds":30}`} {
				waiting := run(t, doc, second, modelUp)
				if today.knownWhileWaiting || waiting.knownWhileWaiting {
					t.Fatalf("%s, model up %v: a waiting turn was known (today %v, %s %v)", second.kind, modelUp, today.knownWhileWaiting, doc, waiting.knownWhileWaiting)
				}
				if today.sendUnknown != waiting.sendUnknown || !slices.Equal(today.sendCats, waiting.sendCats) {
					t.Fatalf("%s, model up %v: a send carries %q unknown %v with %s, %q unknown %v untagged today",
						second.kind, modelUp, waiting.sendCats, waiting.sendUnknown, doc, today.sendCats, today.sendUnknown)
				}
				if modelUp == waiting.sendUnknown || modelUp && !slices.Equal(waiting.sendCats, []string{"finance"}) {
					t.Fatalf("%s, model up %v, %s: send %q unknown %v", second.kind, modelUp, doc, waiting.sendCats, waiting.sendUnknown)
				}
			}
		}
	}

	// A newer turn at work: the send cannot tag the turn waiting and carries categories_unknown.
	x := newThrottled(t)
	x.setThrottle(`{"debounce_seconds":30}`)
	x.ends("c-main", x.owner("Plan.", "Done."))
	x.ends("c-main", x.owner("Pay the invoice.", "Paid."))
	x.h.SetSessions(machine, proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusWorking})
	if cats, unknown := x.send("c-main"); !unknown || cats != nil {
		t.Fatalf("a waiting turn behind a working one sent %q, unknown %v", cats, unknown)
	}
	if x.known("c-main") {
		t.Fatal("a waiting turn behind a working one was known")
	}
}

// The setting: its defaults, a sparse change merged over them, the range checks (on the numbers as given, before they
// become durations), the shape checks, and an unchanged value.
func TestThrottleSetting(t *testing.T) {
	x := newThrottled(t)
	ctx := t.Context()
	if doc, err := x.c.ThrottleDocument(ctx); err != nil || doc != `{"skip_background":false,"debounce_seconds":0,"background_minutes":10}` {
		t.Fatalf("defaults: %s %v", doc, err)
	}
	summary, card, apply, err := x.c.SetThrottle(ctx, json.RawMessage(`{"debounce_seconds":30}`))
	if err != nil || summary != "" || card == nil || apply == nil {
		t.Fatalf("a change: %q %v", summary, err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	if doc, _ := x.c.ThrottleDocument(ctx); doc != `{"skip_background":false,"debounce_seconds":30,"background_minutes":10}` {
		t.Fatalf("after the change: %s", doc)
	}
	if summary, card, _, err := x.c.SetThrottle(ctx, json.RawMessage(` {"debounce_seconds":30} `)); err != nil || card != nil || !strings.Contains(summary, "unchanged") {
		t.Fatalf("an unchanged value: %q %v", summary, err)
	}
	for _, bad := range []string{`{"debounce_seconds":-1}`, `{"debounce_seconds":601}`, `{"background_minutes":0}`,
		`{"background_minutes":61}`, `{"debounce_seconds":36028797018963968}`, `{"debounce_seconds":-36028797018963968}`,
		`{"background_minutes":9007199254740993}`, `{"other":1}`, `[]`, `null`, `{"debounce_seconds":1} {}`, `{"debounce_seconds":1} x`} {
		if _, _, _, err := x.c.SetThrottle(ctx, json.RawMessage(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
