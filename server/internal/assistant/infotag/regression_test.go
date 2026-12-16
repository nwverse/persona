package infotag

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The tagging's guarantees on the manager's own store (Postgres, with assistant_info_tag_turns): while a turn waits to
// be tagged every use takes it as untagged, a send included, a restart too, and no turn is taken as covered before a
// tagging read it, however turns end around it.

// openStore is an own migrated manager database for one test; the test is skipped without the test database.
func openStore(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("set " + dbtest.Env + " to run the tagging on Postgres")
	}
	own, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatalf("own database: %v", err)
	}
	t.Cleanup(drop)
	pg, err := db.Open(t.Context(), own, db.ManagerSet)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pg.Close)
	return pg
}

// onStore is the tagging on pg, with sessions of its own beside the usual ones.
func onStore(t *testing.T, pg *db.DB, wrap func(platformtest.CallFunc) platformtest.CallFunc) *throttled {
	x := newThrottledOn(t, pg, wrap)
	for _, sid := range []string{"c-new", "c-inbox", "c-race", "c-burst"} {
		x.h.spaces[sid] = ""
	}
	x.h.SetSessions(machine,
		proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-new", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-inbox", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-race", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-burst", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c-all", Space: "all", Assistant: true, Status: proto.StatusIdle})
	return x
}

// A send while background turns are held back tags them on the spot: it carries what they hold (or
// categories_unknown), never the categories from before them.
func TestASendTagsHeldBackgroundTurns(t *testing.T) {
	x := onStore(t, openStore(t), nil)
	x.setThrottle(`{"skip_background":true}`)
	x.ends("c-main", x.owner("Plan the week.", "Here is the plan."))
	x.clk.Advance(time.Minute)
	x.ends("c-main", x.auto(proto.SourceNotice, "Task done: the bank invoice is paid and the doctor prescribed medicine.", "Noted."))
	if !x.h.waiting.Has("c-main") {
		t.Fatal("the background turn was not held back")
	}
	x.clk.Advance(2 * time.Minute) // well inside the background window
	cats, unknown := x.send("c-main")
	if !unknown && (!slices.Contains(cats, "finance") || !slices.Contains(cats, "health")) {
		t.Fatalf("a send during the background window carried %q (unknown %v) while the held turn holds finance and health", cats, unknown)
	}
}

// Turns waiting to be tagged survive a restart: a conversation never tagged stays untagged rather than tagged with
// none, a tagged one does not take its newer turns as covered, and the restarted manager takes both up as waiting, so
// every use treats them as untagged and a send tags them.
func TestWaitingTurnsSurviveARestart(t *testing.T) {
	pg := openStore(t)
	before := onStore(t, pg, nil)
	before.setThrottle(`{"skip_background":true}`)
	before.ends("c-main", before.owner("Plan the week.", "Here is the plan."))
	before.ends("c-new", before.auto(proto.SourceSupervision, "Task done: salary transfer and doctor lab report ready.", "Noted."))
	before.ends("c-main", before.auto(proto.SourceSupervision, "Task done: the bank invoice is paid.", "Noted."))
	if !before.h.waiting.Has("c-new") || !before.h.waiting.Has("c-main") {
		t.Fatal("the background turns were not held back before the restart")
	}
	before.h.waiting.Stop() // the manager stops: its timers and what it kept in memory are gone

	after := onStore(t, pg, nil)
	after.tr = before.tr // the transcripts are the computer's: a restart of the manager keeps them
	after.serve(nil)
	cats, tagged, ok := after.c.CategoryState(t.Context(), "c-new")
	if tagged || len(cats) != 0 || !ok {
		t.Fatalf("after the restart a conversation never tagged reads tagged %v with %q (ok %v)", tagged, cats, ok)
	}
	after.c.Recover(t.Context())
	for _, sid := range []string{"c-new", "c-main"} {
		if after.known(sid) {
			t.Fatalf("after the restart %s was taken as known", sid)
		}
	}
	for _, c := range []struct {
		sid  string
		want []string
	}{{"c-new", []string{"finance", "health"}}, {"c-main", []string{"finance"}}} {
		if cats, unknown := after.send(c.sid); unknown || !slices.Equal(cats, c.want) || !after.known(c.sid) {
			t.Fatalf("a send to %s after the restart carried %q (unknown %v), want %q", c.sid, cats, unknown, c.want)
		}
	}
	if text := after.model.lastText(); !strings.Contains(text, "bank invoice") || strings.Contains(text, "Plan the week") {
		t.Fatalf("the send to c-main after the restart tagged the wrong turns:\n%s", text)
	}

	// Left alone, the restarted manager tags what waited once the background window has passed.
	before.ends("c-new", before.auto(proto.SourceSupervision, "Task done: the release is out.", "Noted."))
	before.h.waiting.Stop()
	later := onStore(t, pg, nil)
	later.tr = before.tr
	later.serve(nil)
	later.c.Recover(t.Context())
	later.advance(10*time.Minute, "c-new")
	if !later.known("c-new") || !slices.Contains(later.categories("c-new"), "work") {
		t.Fatalf("the restarted manager did not tag the waiting turn: known %v, %q", later.known("c-new"), later.categories("c-new"))
	}
}

// An Inbox item (a notice titled Inbox, as the Inbox writes it) is someone else's words: it is tagged when its turn
// ends, never held back as a background turn.
func TestInboxItemsAreNotBackgroundTurns(t *testing.T) {
	x := onStore(t, openStore(t), nil)
	x.setThrottle(`{"skip_background":true}`)
	src := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
	x.tr.user("c-inbox", prompts.MessageSourceText("New email from Clinic: your doctor lab results and bank invoice are attached.", src))
	x.tr.assistant("c-inbox", "Logged your email.")
	x.ended("c-inbox")
	if x.model.calls() != 1 {
		t.Fatalf("an Inbox item was held back as a background turn: %d model calls", x.model.calls())
	}
	if cats, _, ok := x.c.CategoryState(t.Context(), "c-inbox"); !ok || !slices.Equal(cats, []string{"finance", "health"}) {
		t.Fatalf("Inbox item categories = %q (ok %v), want finance and health", cats, ok)
	}
}

// A turn that ends while the tagging of the one before it reads the transcript is not lost: the tagging covers what it
// read, and the next one the rest, so neither turn is tagged twice or skipped.
func TestATurnEndingDuringATaggingIsNotLost(t *testing.T) {
	inRead, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	x := onStore(t, openStore(t), func(next platformtest.CallFunc) platformtest.CallFunc {
		return func(ctx context.Context, m, method string, params any) (any, error) {
			if method == assistantwire.DeviceSessionItems {
				once.Do(func() {
					inRead <- struct{}{}
					<-release
				})
			}
			return next(ctx, m, method, params)
		}
	})
	x.tr.write("c-race", x.owner("I'm pregnant", "Congratulations!"))
	x.h.waiting.Set("c-race", true)
	x.c.TurnStart(t.Context(), machine, "c-race")
	<-inRead // the first tagging is about to read the transcript
	x.tr.write("c-race", x.owner("ok thanks", "You're welcome."))
	x.h.waiting.Set("c-race", true)
	close(release)
	x.join("c-race")
	x.c.TurnSettled(t.Context(), machine, "c-race")
	if cats, _, ok := x.c.CategoryState(t.Context(), "c-race"); !ok || !slices.Contains(cats, "health") || x.h.waiting.Has("c-race") {
		t.Fatalf("the first turn was lost: %q, waiting %v, %d calls", cats, x.h.waiting.Has("c-race"), x.model.calls())
	}
}

// A burst of more turns than a node pages by turns (ten) is tagged whole: the tagging reads by seq, not by turns.
func TestABurstOfTurnsIsTaggedWhole(t *testing.T) {
	x := onStore(t, openStore(t), func(next platformtest.CallFunc) platformtest.CallFunc {
		return func(ctx context.Context, m, method string, params any) (any, error) {
			if p, ok := params.(map[string]any); ok && method == assistantwire.DeviceSessionItems {
				if n, ok := p["turns"].(int); ok && n > 10 {
					p = maps.Clone(p)
					p["turns"] = 10 // what a node answers at most
					params = p
				}
			}
			return next(ctx, m, method, params)
		}
	})
	x.setThrottle(`{"debounce_seconds":30}`)
	x.ends("c-burst", x.owner("Start.", "OK."))
	x.clk.Advance(time.Second)
	x.ends("c-burst", x.owner("Pay the bank invoice.", "Paid."))
	for i := range 11 {
		x.ends("c-burst", x.owner("Hello "+strconv.Itoa(i), "Hi "+strconv.Itoa(i)))
	}
	x.advance(30*time.Second, "c-burst")
	if cats, _, _ := x.c.CategoryState(t.Context(), "c-burst"); !slices.Contains(cats, "finance") || x.h.waiting.Has("c-burst") {
		t.Fatalf("the burst's oldest turn was lost: %q, waiting %v", cats, x.h.waiting.Has("c-burst"))
	}
}

// A turn Persona injected is a turn of its own even on a node that pages by turns and ignores after_seq (an older
// one): what it answers before the seq covered is left out, and the injected turn's words are tagged or held back.
func TestAnInjectedTurnIsReadAsItsOwnTurn(t *testing.T) {
	var mu sync.Mutex
	var flat []proto.Item
	x := onStore(t, openStore(t), func(platformtest.CallFunc) platformtest.CallFunc {
		return func(_ context.Context, _, method string, params any) (any, error) {
			if method != assistantwire.DeviceSessionItems {
				return nil, assistantwire.ErrNoDevice
			}
			p, _ := params.(map[string]any)
			n, _ := p["turns"].(int)
			mu.Lock()
			defer mu.Unlock()
			start, seen := len(flat), 0
			for start > 0 && seen < min(max(n, 1), 10) {
				start--
				if transcript.IsPagePrompt(flat[start]) {
					seen++
				}
			}
			return map[string]any{"items": slices.Clone(flat[start:])}, nil
		}
	})
	x.setThrottle(`{"skip_background":true}`)
	add := func(items ...proto.Item) {
		mu.Lock()
		flat = append(flat, items...)
		mu.Unlock()
	}
	add(proto.Item{ID: "u1", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Plan the week.", ClientMsgID: "owner-1"},
		proto.Item{ID: "a1", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Here is the plan."})
	x.ended("c-main")
	x.clk.Advance(time.Minute)
	notice := "🔔 任务「bank invoice payment」做完了\n这是 Persona 的任务通知" // i18n-ignore: the task notice Persona injects
	if prompts.ParseInjected(notice) == nil {
		t.Fatal("the notice must read as one Persona injected")
	}
	add(proto.Item{ID: "u2", Seq: 10, Role: "user", Kind: proto.KindText, Text: notice},
		proto.Item{ID: "a2", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Noted."})
	x.ended("c-main")
	held := x.model.calls() == 1 && x.h.waiting.Has("c-main")
	if cats, _, _ := x.c.CategoryState(t.Context(), "c-main"); !held && !slices.Contains(cats, "finance") {
		t.Fatalf("the injected turn was neither held back (%d calls, waiting %v) nor tagged (%q, last text %q)",
			x.model.calls(), x.h.waiting.Has("c-main"), cats, x.model.lastText())
	}
	if cats, unknown := x.send("c-main"); unknown || !slices.Contains(cats, "finance") {
		t.Fatalf("a send after the injected turn carried %q (unknown %v)", cats, unknown)
	}
}

// A conversation whose track's defaults covered every category keeps them as its own: when the owner shrinks the
// track's defaults, it does not read as tagged with none.
func TestACoveredConversationKeepsItsCategoriesWhenTheTrackShrinks(t *testing.T) {
	x := onStore(t, openStore(t), nil)
	x.ends("c-all", x.owner("My doctor prescribed medicine and my bank invoice is due.", "Recorded."))
	if x.model.calls() != 0 {
		t.Fatalf("a covered conversation asked the model %d times", x.model.calls())
	}
	x.h.floors["all"] = nil // the owner edits the track: no default categories any more
	if cats, tagged, ok := x.c.CategoryState(t.Context(), "c-all"); !tagged || !ok || !slices.Equal(cats, fakeCategories) {
		t.Fatalf("after the track's defaults shrank: %q tagged %v ok %v", cats, tagged, ok)
	}
}

// A conversation that is not tagged (not an assistant conversation) leaves nothing behind in the wait book, however
// many of its turns end.
func TestConversationsThatAreNotTaggedKeepNothing(t *testing.T) {
	x := onStore(t, openStore(t), nil)
	x.h.SetSessions(machine, proto.Session{SessionID: "agent-1", Status: proto.StatusIdle})
	for range 4 {
		x.ended("agent-1")
		x.clk.Advance(time.Minute)
	}
	if x.h.waiting.Keeps("agent-1") {
		t.Fatal("the wait book keeps a conversation that is not tagged")
	}
	if _, found, err := x.h.Store().(*db.DB).InfoTagTurnsOf(t.Context(), "agent-1"); err != nil || found {
		t.Fatalf("the store counts its turn ends: %v %v", found, err)
	}
}

// The settle timer a minute after a turn's end does not cut a longer debounce window short.
func TestTheSettleTimerWaitsForTheDebounce(t *testing.T) {
	x := onStore(t, openStore(t), nil)
	x.setThrottle(`{"debounce_seconds":300}`)
	x.ends("c-main", x.owner("Turn 1.", "Reply 1."))
	if x.model.calls() != 1 {
		t.Fatalf("turn 1: %d calls", x.model.calls())
	}
	x.clk.Advance(10 * time.Second)
	x.ends("c-main", x.owner("Turn 2.", "Reply 2."))
	x.clk.Advance(time.Minute)
	x.c.TurnSettled(t.Context(), machine, "c-main")
	if x.model.calls() != 1 {
		t.Fatalf("the settle timer tagged inside a 300 s window: %d calls", x.model.calls())
	}
	x.advance(230*time.Second, "c-main")
	if x.model.calls() != 2 || x.h.waiting.Has("c-main") {
		t.Fatalf("the window's end: %d calls, waiting %v", x.model.calls(), x.h.waiting.Has("c-main"))
	}
}

// Numbers whose duration would overflow are refused, not wrapped into range.
func TestThrottleRejectsOverflowingNumbers(t *testing.T) {
	x := onStore(t, openStore(t), nil)
	for _, raw := range []string{`{"debounce_seconds":36028797018963968}`, `{"debounce_seconds":-36028797018963968}`,
		`{"background_minutes":9007199254740993}`} {
		if _, _, _, err := x.c.SetThrottle(t.Context(), json.RawMessage(raw)); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}
