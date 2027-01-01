package frontlane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// desk is the relay queue, the hand-over book and the lead, which outlive a manager.
type desk struct {
	mu      sync.Mutex
	saved   map[string]json.RawMessage
	book    *relayfold.HandoverBook
	waiting []relay.Message
	to      map[string]string // the lead of each hand-over
	got     []string          // what the lead was given, by once_id
	full    bool              // the queue cannot be saved
	kept    []quoteverify.Request
	busy    string
	looked  int
}

func newDesk() *desk {
	d := &desk{saved: map[string]json.RawMessage{}, to: map[string]string{}}
	d.restart()
	return d
}

func (d *desk) restart() {
	d.book = &relayfold.HandoverBook{}
	d.book.Bind(func() relayfold.HandoverStore { return d }, nil)
}

func (d *desk) Setting(_ context.Context, key string, out any) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	raw, ok := d.saved[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (d *desk) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.saved[key] = raw
	return err
}

func (d *desk) EnqueueOnce(to string, msg relay.Message) (saved, added bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.full {
		return false, false
	}
	if slices.ContainsFunc(d.waiting, func(m relay.Message) bool { return relay.MessageID(to, m) == relay.MessageID(to, msg) }) {
		return true, false
	}
	d.waiting, d.to[msg.Handover] = append(d.waiting, msg), to
	return true, true
}

func (d *desk) Withdraw(_, handover string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	before := len(d.waiting)
	d.waiting = slices.DeleteFunc(d.waiting, func(m relay.Message) bool { return m.Handover == handover && m.TriedAt.IsZero() })
	return len(d.waiting) < before
}

// goIn has the lead take what waits. A message that may have been sent before goes in only when the lead does not have it.
func (d *desk) goIn(told bool) {
	d.mu.Lock()
	waiting := d.waiting
	d.waiting = nil
	for _, m := range waiting {
		if m.TriedAt.IsZero() || !slices.Contains(d.got, m.OnceID) {
			d.got = append(d.got, m.OnceID)
		}
	}
	d.mu.Unlock()
	for _, m := range waiting {
		if told {
			d.book.WentIn(d.to[m.Handover], m.From, m.Handover, "", m.At)
		}
	}
}

func (d *desk) title(_ context.Context, id string) string {
	return map[string]string{"main": "Main", "lead-1": "Website"}[id]
}

func (d *desk) leads() Leads {
	return NewLeads(d.book, d, d.title, func(_ context.Context, _ string, q quoteverify.Request) { d.kept = append(d.kept, q) },
		func(context.Context, string) string { return d.busy }, func(context.Context, string) { d.looked++ })
}

// toLead is a world whose messages go to the lead, and next is the manager after a restart over the same store.
func toLead(st *memStore, d *desk, shown map[string]assistantwire.FrontLaneAnswer) (*world, *module) {
	m := &module{outcome: modapi.OwnerMessageLeadTo}
	w := newWorld(st, m, shown)
	w.desk, w.lane.leads = d, d.leads()
	return w, m
}

func back(of, id, text string) assistantwire.SendParams {
	p := message(id, text)
	p.Params[assistantwire.FrontLaneBackParam] = of
	return p
}

// The lead gets the owner's words as a quote that says where they were written, and one receipt follows the hand-over.
func TestHandToLead(t *testing.T) {
	d, shown := newDesk(), map[string]assistantwire.FrontLaneAnswer{}
	d.busy = assistantwire.FrontLaneBusy
	w, _ := toLead(newStore(), d, shown)
	if taken, err := w.lane.Take(t.Context(), message("m1", "Move the button up")); !taken || err != nil {
		t.Fatal(taken, err)
	}
	if len(d.waiting) != 1 || d.looked != 1 {
		t.Fatalf("%d messages wait for the lead", len(d.waiting))
	}
	msg := d.waiting[0]
	if q := msg.Quote; q == nil || q.Text != "Move the button up" || q.Conversation != "main" || q.MessageID != "m1" || q.At.IsZero() || q.Truncated ||
		msg.From != "main" || msg.FromTitle != "Main" || msg.Tool != "conversation_send" || strings.Contains(msg.Text, "button") || !msg.TriedAt.IsZero() {
		t.Errorf("the lead gets %+v with %+v", msg, msg.Quote)
	}
	if len(d.kept) != 1 || d.kept[0].MessageID != "m1" {
		t.Errorf("quotes that its tasks can cite: %+v", d.kept)
	}
	if Words(msg) != "Move the button up" || Words(relay.Message{Quote: msg.Quote, Handover: "handover_1"}) != "" {
		t.Error("the words to give back are not the message's")
	}
	if len(shown) != 1 {
		t.Fatalf("%d receipts", len(shown))
	}
	var id string
	var a assistantwire.FrontLaneAnswer
	for id, a = range shown {
	}
	if a.Said != "Move the button up" || a.Answer != "" || a.Lead == nil || *a.Lead != (assistantwire.FrontLaneLead{ID: "lead-1", Title: "Website", State: assistantwire.FrontLaneWaiting, Waits: assistantwire.FrontLaneBusy}) {
		t.Errorf("the receipt is %+v, %+v", a, a.Lead)
	}
	if ReceiptOf(msg.Handover) != id || ReceiptOf("handover_1") != "" {
		t.Errorf("the receipt of %s is %s, want %s", msg.Handover, ReceiptOf(msg.Handover), id)
	}
	stored, err := json.Marshal(assistantwire.FeedNoticeBody{Text: "t", FrontLane: &a})
	if err != nil {
		t.Fatal(err)
	}
	now := func() assistantwire.FrontLaneLead {
		t.Helper()
		var body assistantwire.FeedNoticeBody
		if err := json.Unmarshal(d.leads().Present(t.Context(), id, stored), &body); err != nil || body.Text != "t" || body.FrontLane.Said != a.Said {
			t.Fatalf("the notice reads %+v, %v", body, err)
		}
		return *body.FrontLane.Lead
	}
	d.goIn(true)
	if got := now(); got.State != assistantwire.FrontLaneHanded || got.Waits != "" {
		t.Errorf("the lead has it, and the receipt says %+v", got)
	}
	d.book.WentIn("main", "lead-1", "", msg.Handover, msg.At.Add(1))
	if got := now(); got.State != assistantwire.FrontLaneAnswered {
		t.Errorf("the lead answered, and the receipt says %+v", got)
	}
	plain := json.RawMessage(`{"text":"the \"lead\" is away"}`)
	if got := d.leads().Present(t.Context(), "feed_1", plain); string(got) != string(plain) {
		t.Errorf("another notice became %s", got)
	}
}

// Wherever a manager stops, the lead has the message once in the end: a retry or the next manager's first message
// finishes what was started, and looks for the message first when it may have gone in.
func TestHandToLeadOnce(t *testing.T) {
	const text = "Move the button up"
	for name, tc := range map[string]struct {
		stop  func(t *testing.T, st *memStore, d *desk, w *world)
		retry bool
	}{
		"between the claim and the hand-over": {func(t *testing.T, st *memStore, d *desk, w *world) {
			if _, err := st.ClaimFrontLane(t.Context(), w.lane.decide(t.Context(), message("m1", text), text, "", 0)...); err == nil {
				t.Fatal("a claim without a message was written")
			}
			c := w.lane.decide(t.Context(), message("m1", text), text, "", 0)[0]
			c.Conversation, c.ClientMsgID, c.At = "main", "m1", testTime
			if _, err := st.ClaimFrontLane(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}, false},
		"with a queue that cannot be saved": {func(t *testing.T, _ *memStore, d *desk, w *world) {
			d.full = true
			if taken, err := w.lane.Take(t.Context(), message("m1", text)); !taken || err == nil {
				t.Fatalf("taken = %v, %v", taken, err)
			}
			d.full = false
		}, true},
		"while it waits": {func(t *testing.T, _ *memStore, _ *desk, w *world) {
			if _, err := w.lane.Take(t.Context(), message("m1", text)); err != nil {
				t.Fatal(err)
			}
		}, true},
		"after it went in, which nobody noted": {func(t *testing.T, _ *memStore, d *desk, w *world) {
			if _, err := w.lane.Take(t.Context(), message("m1", text)); err != nil {
				t.Fatal(err)
			}
			d.goIn(false)
		}, true},
		"after it went in": {func(t *testing.T, _ *memStore, d *desk, w *world) {
			if _, err := w.lane.Take(t.Context(), message("m1", text)); err != nil {
				t.Fatal(err)
			}
			d.goIn(true)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			st, d, shown := newStore(), newDesk(), map[string]assistantwire.FrontLaneAnswer{}
			st.strict = true
			w, _ := toLead(st, d, shown)
			tc.stop(t, st, d, w)
			d.restart()
			w, m := toLead(st, d, shown)
			w.works = false // and the conversation is idle by now
			if !tc.retry {
				if err := w.lane.Recover(t.Context(), "main"); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if taken, err := w.lane.Take(t.Context(), message("m1", text)); !taken || err != nil {
					t.Fatalf("the retry goes to the conversation as well: %v, %v", taken, err)
				}
			}
			d.goIn(true)
			if len(d.got) != 1 || len(d.waiting) != 0 || len(shown) != 1 || m.asked != 0 {
				t.Errorf("the lead has it %d times and %d wait, %d receipts, asked again %d times", len(d.got), len(d.waiting), len(shown), m.asked)
			}
		})
	}
}

// Send to Persona instead: the conversation gets a message only when the lead surely does not.
func TestBackFromLead(t *testing.T) {
	const text = "Move the button up"
	for name, tc := range map[string]struct {
		before  func(st *memStore, d *desk, w *world)
		taken   bool // the lead keeps it
		failed  bool
		state   assistantwire.FrontLaneState
		waiting int
	}{
		"it waits":                 {state: assistantwire.FrontLaneReturned},
		"the lead is offline":      {before: func(_ *memStore, d *desk, _ *world) { d.busy = assistantwire.FrontLaneOffline }, state: assistantwire.FrontLaneReturned},
		"the lead has it":          {before: func(_ *memStore, d *desk, _ *world) { d.goIn(true) }, taken: true, state: assistantwire.FrontLaneHanded},
		"the lead may have it":     {before: func(_ *memStore, d *desk, _ *world) { d.waiting[0].TriedAt = testTime }, taken: true, state: assistantwire.FrontLaneWaiting, waiting: 1},
		"the claim cannot be kept": {before: func(st *memStore, _ *desk, _ *world) { st.stuck = errors.New("database away") }, failed: true, state: assistantwire.FrontLaneWaiting, waiting: 1},
	} {
		t.Run(name, func(t *testing.T) {
			st, d, shown := newStore(), newDesk(), map[string]assistantwire.FrontLaneAnswer{}
			w, _ := toLead(st, d, shown)
			if _, err := w.lane.Take(t.Context(), message("m1", text)); err != nil {
				t.Fatal(err)
			}
			if tc.before != nil {
				tc.before(st, d, w)
			}
			p := back("m1", "m2", text)
			taken, err := w.lane.Take(t.Context(), p)
			if taken != tc.taken || (err != nil) != tc.failed {
				t.Fatalf("taken = %v, %v", taken, err)
			}
			if _, left := p.Params[assistantwire.FrontLaneBackParam]; left {
				t.Error("the request goes on with the message")
			}
			c := st.one("m1")
			lead := w.lane.leads.receipt(t.Context(), db.FrontLaneClaim{Conversation: "main", ClientMsgID: "m1", Lead: "lead-1"})
			if len(d.waiting) != tc.waiting || lead.State != tc.state || (c.Claim == db.FrontLaneMain) != (!tc.taken && !tc.failed) {
				t.Errorf("%d wait for the lead, the receipt says %q and the claim %q", len(d.waiting), lead.State, c.Claim)
			}
			if tc.taken || tc.failed {
				return
			}
			// A late retry of the first send is not a second message.
			if taken, err := w.lane.Take(t.Context(), message("m1", text)); !taken || err != nil {
				t.Errorf("the first one goes to the conversation as well: %v, %v", taken, err)
			}
			// A retry goes the same way, and another device that asks for it as well is refused, until the first one failed.
			for i, again := range []assistantwire.SendParams{back("m1", "m2", text), message("m2", text), back("m1", "m3", text), back("m1", "m3", text)} {
				if i == 3 {
					_ = st.FrontLaneNotTold(t.Context(), "main", "m2")
				}
				if taken, err := w.lane.Take(t.Context(), again); taken || (err != nil) != (i == 2) {
					t.Errorf("try %d goes to %v, %v", i, taken, err)
				}
			}
			if err := w.lane.Recover(t.Context(), "main"); err != nil || len(d.waiting) != 0 || len(d.got) != 0 {
				t.Errorf("the lead gets it after all (%v)", err)
			}
		})
	}
}

// A manager that stops while a message is taken back leaves it with one of them: a retry says with whom.
func TestBackAfterARestart(t *testing.T) {
	const text = "Move the button up"
	for name, returned := range map[string]bool{"before the claim changed": false, "after the claim changed": true} {
		t.Run(name, func(t *testing.T) {
			st, d := newStore(), newDesk()
			w, _ := toLead(st, d, map[string]assistantwire.FrontLaneAnswer{})
			if _, err := w.lane.Take(t.Context(), message("m1", text)); err != nil {
				t.Fatal(err)
			}
			d.waiting = nil // it left the lead's queue, and then the manager stopped
			if returned {
				if ok, err := st.ReturnFrontLane(t.Context(), "main", "m1", 0, "m2"); !ok || err != nil {
					t.Fatal(ok, err)
				}
			}
			d.restart()
			w, m := toLead(st, d, map[string]assistantwire.FrontLaneAnswer{})
			taken, err := w.lane.Take(t.Context(), back("m1", "m2", text))
			d.goIn(true)
			if err != nil || taken == returned || len(d.got) == 1 == returned || m.asked != 0 {
				t.Errorf("the conversation has it: %v, and the lead %d times (%v)", !taken, len(d.got), err)
			}
		})
	}
}

// Taking a message back while the lead takes it leaves it with exactly one of them.
func TestBackRacesTheLead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 50 {
			st, d := newStore(), newDesk()
			w, _ := toLead(st, d, map[string]assistantwire.FrontLaneAnswer{})
			if _, err := w.lane.Take(t.Context(), message("m1", "Move it")); err != nil {
				t.Fatal(err)
			}
			var taken bool
			var wg sync.WaitGroup
			wg.Go(func() { taken, _ = w.lane.Take(t.Context(), back("m1", "m2", "Move it")) })
			wg.Go(func() { d.goIn(true) })
			wg.Wait()
			if d.goIn(true); taken != (len(d.got) == 1) {
				t.Fatalf("the lead has it: %v, and the conversation: %v", len(d.got) == 1, !taken)
			}
		}
	})
}

func TestTellOfALead(t *testing.T) {
	d, st := newDesk(), newStore()
	w, _ := toLead(st, d, map[string]assistantwire.FrontLaneAnswer{})
	if _, err := w.lane.Take(t.Context(), message("m1", "Move the button up")); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"client_msg_id": "m2", "text": "And the other thing"}
	if err := Tell(t.Context(), st, d.title, "main", params); err != nil {
		t.Fatal(err)
	}
	if text := params["text"].(string); !strings.Contains(text, "Move the button up\n  Handed to: Website") || !strings.HasSuffix(text, "\nAnd the other thing") {
		t.Errorf("the conversation is told %q", text)
	}
}

// One thought sent as several messages has one taker, and is decided about once.
func TestGroup(t *testing.T) {
	next := func(id, follows, text string) assistantwire.SendParams {
		p := message(id, text)
		p.Params[assistantwire.FrontLaneFollowsParam] = follows
		return p
	}
	for name, tc := range map[string]struct {
		first  *module
		change func(st *memStore, w *world)
		second string
		claim  string // of the second and the third
		asked  int
	}{
		"after work for the conversation":      {first: &module{outcome: modapi.OwnerMessageMain}, claim: db.FrontLaneMain, asked: 1},
		"after a lead's":                       {first: &module{outcome: modapi.OwnerMessageLeadTo}, claim: db.FrontLaneLead, asked: 1},
		"after a correction":                   {first: &module{outcome: modapi.OwnerMessageSteer}, claim: db.FrontLaneSteer, asked: 1},
		"after an answer, which takes no more": {first: &module{outcome: modapi.OwnerMessageAnswer, answer: "Two left."}, claim: db.FrontLaneFront, asked: 3},
		"with a lead's name":                   {first: &module{outcome: modapi.OwnerMessageMain}, second: "Website: move the button", claim: db.FrontLaneMain, asked: 3},
		"a lead that is not offered any more": {first: &module{outcome: modapi.OwnerMessageLeadTo}, claim: db.FrontLaneMain, asked: 1, change: func(_ *memStore, w *world) {
			w.lane.message = func(_ context.Context, text string) modapi.OwnerMessage { return modapi.OwnerMessage{Text: text} }
		}},
		"a claim that is gone": {first: &module{outcome: modapi.OwnerMessageAnswer, answer: "a"}, claim: db.FrontLaneMain, asked: 1, change: func(st *memStore, _ *world) {
			st.rows = nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			st, d, shown := newStore(), newDesk(), map[string]assistantwire.FrontLaneAnswer{}
			w, _ := toLead(st, d, shown)
			w.lane.router = tc.first
			if _, err := w.lane.Take(t.Context(), message("m1", "About the button")); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(st, w)
			}
			for i, id := range []string{"m2", "m3"} {
				p := next(id, fmt.Sprintf("m%d", i+1), cmp.Or(tc.second, "on the first page"))
				taken, err := w.lane.Take(t.Context(), p)
				c := st.one(id)
				if err != nil || c.Claim != tc.claim || taken != (tc.claim == db.FrontLaneFront || tc.claim == db.FrontLaneLead) {
					t.Errorf("%s: claim %q, taken %v, %v; want %q", id, c.Claim, taken, err, tc.claim)
				}
				if _, left := p.Params[assistantwire.FrontLaneFollowsParam]; left {
					t.Error("the request goes on with the message")
				}
				if tc.change != nil {
					return
				}
			}
			if tc.first.asked != tc.asked {
				t.Errorf("asked %d times, want %d", tc.first.asked, tc.asked)
			}
			if want := map[bool]int{true: 3}[tc.claim == db.FrontLaneLead]; len(d.waiting) != want {
				t.Errorf("%d wait for the lead, want %d", len(d.waiting), want)
			}
		})
	}
}

// What was answered or handed on just before is there for the decision about a follow-up, with a lead only while it is
// offered.
func TestEarlierForTheDecision(t *testing.T) {
	st, d := newStore(), newDesk()
	w, m := toLead(st, d, map[string]assistantwire.FrontLaneAnswer{})
	now := time.Now()
	for i, c := range []db.FrontLaneClaim{
		{Claim: db.FrontLaneLead, Said: "Yesterday's", Lead: "lead-1", At: now.Add(-2 * time.Hour)},
		{Claim: db.FrontLaneFront, Said: "How many?", Answer: "Two.", At: now.Add(-3 * time.Minute)},
		{Claim: db.FrontLaneLead, Said: "Book it", Lead: "lead-gone", At: now.Add(-2 * time.Minute)},
		{Claim: db.FrontLaneLead, Said: "Move it", Lead: "lead-1", At: now.Add(-time.Minute)},
	} {
		c.Conversation, c.ClientMsgID = "main", fmt.Sprint("e", i)
		if _, err := st.ClaimFrontLane(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.lane.Take(t.Context(), message("m1", "And up a bit")); err != nil {
		t.Fatal(err)
	}
	want := []modapi.OwnerMessageAnswered{{Said: "How many?", Answer: "Two."}, {Said: "Move it", Lead: "lead-1"}}
	if got := m.routed[0].Earlier; !slices.Equal(got, want) {
		t.Errorf("earlier = %+v, want %+v", got, want)
	}
}

// Two requests in one message have a taker each, with its own words. Whatever a retry finds, neither is done twice or lost.
func TestSplit(t *testing.T) {
	const first, second = "Move the button up,", "and how many are left?"
	const text = first + " " + second
	to := func(outcome string) modapi.OwnerMessageThen {
		then := modapi.OwnerMessageThen{At: len(first) + 1, Outcome: outcome}
		if outcome == modapi.OwnerMessageLeadTo {
			then.Lead = "lead-2"
		}
		return then
	}
	type want struct {
		taken, steers          bool
		said                   string // what goes to the conversation
		leads, answers, claims int
	}
	for name, tc := range map[string]struct {
		m    *module
		want want
	}{
		"a lead's and the conversation's":   {&module{outcome: modapi.OwnerMessageLeadTo, then: to(modapi.OwnerMessageMain)}, want{said: second, leads: 1, claims: 2}},
		"the conversation's and a lead's":   {&module{outcome: modapi.OwnerMessageMain, then: to(modapi.OwnerMessageLeadTo)}, want{said: first, leads: 1, claims: 2}},
		"two leads'":                        {&module{outcome: modapi.OwnerMessageLeadTo, then: to(modapi.OwnerMessageLeadTo)}, want{taken: true, leads: 2, claims: 2}},
		"a lead's and a question":           {&module{outcome: modapi.OwnerMessageLeadTo, then: to(modapi.OwnerMessageAnswer), answer: "Two."}, want{taken: true, leads: 1, answers: 1, claims: 2}},
		"a question that has no answer":     {&module{outcome: modapi.OwnerMessageLeadTo, then: to(modapi.OwnerMessageAnswer)}, want{said: second, leads: 1, claims: 2}},
		"a correction and a lead's":         {&module{outcome: modapi.OwnerMessageSteer, then: to(modapi.OwnerMessageLeadTo)}, want{said: first, steers: true, leads: 1, claims: 2}},
		"nothing that can be taken":         {&module{outcome: modapi.OwnerMessageAnswer, then: to(modapi.OwnerMessageMain)}, want{said: text, claims: 1}},
		"a correction and work":             {&module{outcome: modapi.OwnerMessageSteer, then: to(modapi.OwnerMessageMain)}, want{said: text, claims: 1}},
		"two of the same lead's":            {&module{outcome: modapi.OwnerMessageLeadTo, then: modapi.OwnerMessageThen{At: 20, Outcome: modapi.OwnerMessageLeadTo, Lead: "lead-1"}}, want{taken: true, leads: 1, claims: 1}},
		"a second lead that is not offered": {&module{outcome: modapi.OwnerMessageLeadTo, then: modapi.OwnerMessageThen{At: 20, Outcome: modapi.OwnerMessageLeadTo, Lead: "lead-x"}}, want{said: text, claims: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			st, d, shown := newStore(), newDesk(), map[string]assistantwire.FrontLaneAnswer{}
			st.strict = true
			manager := func() (*world, *module) {
				w, _ := toLead(st, d, shown)
				m := &module{outcome: tc.m.outcome, then: tc.m.then, answer: tc.m.answer}
				w.lane.router = m
				w.lane.message = func(_ context.Context, text string) modapi.OwnerMessage {
					return modapi.OwnerMessage{Text: text, Leads: []modapi.OwnerMessageLead{{ID: "lead-1", Title: "Website"}, {ID: "lead-2", Title: "Travel"}}}
				}
				return w, m
			}
			check := func(w *world, when string) {
				t.Helper()
				p := message("m1", text)
				taken, err := w.lane.Take(t.Context(), p)
				steers, _ := p.Params[interjects].(bool)
				got := want{taken: taken, steers: steers, leads: len(d.waiting) + len(d.got), answers: 0, claims: len(st.of("main", "m1"))}
				if !taken {
					got.said, _ = p.Params["text"].(string)
				}
				for _, a := range shown {
					if a.Answer != "" {
						got.answers++
					}
					if a.Said == text && tc.want.claims > 1 {
						t.Errorf("%s: a receipt for one request has both", when)
					}
				}
				if err != nil || got != tc.want {
					t.Errorf("%s: %+v, %v; want %+v", when, got, err, tc.want)
				}
			}
			w, _ := manager()
			if tc.want.leads > 0 {
				d.full = true // the claims are written, and the hand-over fails
				if _, err := w.lane.Take(t.Context(), message("m1", text)); err == nil {
					t.Fatal("a request that no lead has was reported as taken")
				}
				d.full = false
			}
			check(w, "first")
			d.goIn(true)
			check(w, "again")
			d.restart()
			w, m := manager()
			w.works = false
			check(w, "after a restart")
			if m.asked != 0 {
				t.Error("decided again")
			}
		})
	}
}

// Send to Persona instead gives back one request, and leaves the other where it is.
func TestBackOfASplit(t *testing.T) {
	const text = "Move the button up, and book the dentist"
	st, d, shown := newStore(), newDesk(), map[string]assistantwire.FrontLaneAnswer{}
	w, m := toLead(st, d, shown)
	m.then = modapi.OwnerMessageThen{At: 20, Outcome: modapi.OwnerMessageMain}
	if taken, err := w.lane.Take(t.Context(), message("m1", text)); taken || err != nil || len(d.waiting) != 1 || len(shown) != 1 {
		t.Fatalf("taken %v, %v, %d wait, shown %v", taken, err, len(d.waiting), shown)
	}
	var receipt assistantwire.FrontLaneAnswer
	for _, receipt = range shown {
	}
	if receipt.ClientMsgID != "m1" || receipt.Part != 1 || receipt.Said != "Move the button up," {
		t.Errorf("the receipt is %+v", receipt)
	}
	p := back("m1", "m2", receipt.Said)
	p.Params[assistantwire.FrontLaneBackPartParam] = float64(receipt.Part)
	if taken, err := w.lane.Take(t.Context(), p); taken || err != nil || len(d.waiting) != 0 || p.Params["text"] != receipt.Said {
		t.Errorf("taken %v, %v, %d wait, sent as %v", taken, err, len(d.waiting), p.Params)
	}
	again := message("m1", text)
	if taken, err := w.lane.Take(t.Context(), again); taken || err != nil || len(d.waiting) != 0 || again.Params["text"] != "and book the dentist" {
		t.Errorf("a retry of the first: taken %v, %v, %d wait, sent as %v", taken, err, len(d.waiting), again.Params)
	}
}
