package frontlane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

var testTime = time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)

// memStore is the claims as the database keeps them.
type memStore struct {
	mu     sync.Mutex
	rows   []db.FrontLaneClaim
	broken error
	stuck  error // claims are read, and not changed
	strict bool  // a claim has to name its message, as in the database
	lost   bool  // the claim is written, and its caller never hears so
}

func (s *memStore) FrontLaneClaims(_ context.Context, conversation, id string) ([]db.FrontLaneClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.of(conversation, id), s.broken
}

func (s *memStore) of(conversation, id string) (out []db.FrontLaneClaim) {
	for _, c := range s.rows {
		if c.Conversation == conversation && c.ClientMsgID == id {
			out = append(out, c)
		}
	}
	return out
}

// one is the first claim on a message to the main conversation.
func (s *memStore) one(id string) db.FrontLaneClaim {
	parts, _ := s.FrontLaneClaims(context.Background(), "main", id)
	if len(parts) == 0 {
		return db.FrontLaneClaim{}
	}
	return parts[0]
}

func (s *memStore) ClaimFrontLane(ctx context.Context, parts ...db.FrontLaneClaim) ([]db.FrontLaneClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := errors.Join(s.broken, ctx.Err()); err != nil {
		return nil, err
	}
	for i, c := range parts {
		if c.Part != i || s.strict && (c.Conversation == "" || c.ClientMsgID == "" || c.At.IsZero()) {
			return nil, errors.New("no message")
		}
	}
	if stands := s.of(parts[0].Conversation, parts[0].ClientMsgID); len(stands) > 0 {
		return stands, nil
	}
	s.rows = append(s.rows, parts...)
	if s.lost {
		s.lost = false
		return nil, errors.New("connection lost")
	}
	return parts, nil
}

func (s *memStore) ReturnFrontLane(_ context.Context, conversation, id string, part int, by string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := errors.Join(s.broken, s.stuck); err != nil {
		return false, err
	}
	for i := range s.rows {
		c := &s.rows[i]
		if c.Conversation == conversation && c.ClientMsgID == id && c.Part == part &&
			(c.Claim == db.FrontLaneLead || c.Claim == db.FrontLaneMain && c.Said == "" && (c.ToldBy == "" || c.ToldBy == by)) {
			c.Claim, c.Lead, c.Said, c.ToldBy = db.FrontLaneMain, "", "", by
			return true, nil
		}
	}
	return false, nil
}

func (s *memStore) FrontLaneTaken(_ context.Context, conversation string, since time.Time, _ int) (out []db.FrontLaneClaim, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.rows {
		if c.Conversation == conversation && !conversations(c) && !c.At.Before(since) {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b db.FrontLaneClaim) int { return a.At.Compare(b.At) })
	return out, nil
}

func (s *memStore) TellFrontLane(_ context.Context, conversation, by string) (out []db.FrontLaneClaim, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if c := &s.rows[i]; c.Conversation == conversation && !conversations(*c) && (c.ToldBy == "" || c.ToldBy == by) {
			c.ToldBy = by
			out = append(out, *c)
		}
	}
	return out, nil
}

func (s *memStore) FrontLaneNotTold(_ context.Context, _, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if s.rows[i].ToldBy == by {
			s.rows[i].ToldBy = ""
		}
	}
	return nil
}

// module decides and answers as the test says.
type module struct {
	outcome string
	routing time.Duration
	answer  string
	writing time.Duration
	asked   int
	then    modapi.OwnerMessageThen
	seen    []modapi.OwnerMessage // what it was asked to answer
	routed  []modapi.OwnerMessage
	mu      sync.Mutex
}

func (m *module) RouteOwnerMessage(ctx context.Context, msg modapi.OwnerMessage) modapi.OwnerMessageRoute {
	m.mu.Lock()
	m.asked++
	m.routed = append(m.routed, msg)
	m.mu.Unlock()
	select {
	case <-time.After(m.routing):
		route := modapi.OwnerMessageRoute{Outcome: m.outcome, By: "model", Then: m.then}
		if route.Outcome == modapi.OwnerMessageLeadTo {
			route.Lead = "lead-1"
		}
		return route
	case <-ctx.Done():
		return modapi.OwnerMessageRoute{Outcome: modapi.OwnerMessageMain, By: "timeout"}
	}
}

func (m *module) AnswerOwnerMessage(ctx context.Context, msg modapi.OwnerMessage) string {
	m.mu.Lock()
	m.seen = append(m.seen, msg)
	m.mu.Unlock()
	select {
	case <-time.After(m.writing):
		return m.answer
	case <-ctx.Done():
		return ""
	}
}

// world is one manager: a second one over the same store is the manager after a restart.
type world struct {
	lane    Lane
	desk    *desk
	shown   map[string]assistantwire.FrontLaneAnswer
	works   bool
	counted []string
	mu      sync.Mutex
}

func newWorld(st *memStore, m *module, shown map[string]assistantwire.FrontLaneAnswer) *world {
	w := &world{shown: shown, works: true, desk: newDesk()}
	w.lane = New(new(Line), st, m, w.desk.leads(),
		func() (string, bool) { return "background", w.works },
		func(_ context.Context, text string) modapi.OwnerMessage {
			return modapi.OwnerMessage{Text: text, Leads: []modapi.OwnerMessageLead{{ID: "lead-1", Title: "Website"}}}
		},
		func(_ context.Context, id string, a assistantwire.FrontLaneAnswer) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.shown[id] = a
			return nil
		},
		func(_, outcome, by string, _ time.Duration) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.counted = append(w.counted, outcome+" "+by)
		})
	return w
}

func newStore() *memStore {
	return &memStore{}
}

func message(id, text string) assistantwire.SendParams {
	return assistantwire.SendParams{MachineID: "m", SessionID: "main", Human: true, FrontLane: true, Params: map[string]any{"client_msg_id": id, "text": text}}
}

func TestTake(t *testing.T) {
	answers := func() *module { return &module{outcome: modapi.OwnerMessageAnswer, answer: "Two left."} }
	for name, tc := range map[string]struct {
		module  *module
		change  func(*world, *assistantwire.SendParams)
		taken   bool
		steers  bool
		counted string
	}{
		"a question it can answer":  {module: answers(), taken: true, counted: "answer model"},
		"work for the conversation": {module: &module{outcome: modapi.OwnerMessageMain}, counted: "main model"},
		"a lead's":                  {module: &module{outcome: modapi.OwnerMessageLeadTo}, taken: true, counted: "route model"},
		"a lead that is not offered": {module: &module{outcome: modapi.OwnerMessageLeadTo}, counted: "main invalid", change: func(w *world, _ *assistantwire.SendParams) {
			w.lane.message = func(_ context.Context, text string) modapi.OwnerMessage { return modapi.OwnerMessage{Text: text} }
		}},
		"too long for a lead": {module: &module{outcome: modapi.OwnerMessageLeadTo}, counted: "main invalid", change: func(_ *world, p *assistantwire.SendParams) {
			p.Params["text"] = strings.Repeat("word ", 500)
		}},
		"a correction": {module: &module{outcome: modapi.OwnerMessageSteer}, steers: true, counted: "steer model"},
		"a correction for the queue": {module: &module{outcome: modapi.OwnerMessageSteer}, counted: "steer model", change: func(_ *world, p *assistantwire.SendParams) {
			p.Params["steer"], p.Params["interject_background"] = false, false
		}},
		"a question it cannot answer":    {module: &module{outcome: modapi.OwnerMessageAnswer}, counted: "answer no_answer"},
		"a late decision":                {module: &module{outcome: modapi.OwnerMessageAnswer, answer: "a", routing: time.Minute}, counted: "main timeout"},
		"a late answer":                  {module: &module{outcome: modapi.OwnerMessageAnswer, answer: "a", writing: time.Minute}, counted: "answer no_answer"},
		"an idle conversation":           {module: answers(), change: func(w *world, _ *assistantwire.SendParams) { w.works = false }},
		"no module":                      {module: answers(), change: func(w *world, _ *assistantwire.SendParams) { w.lane.router = nil }},
		"an app that shows no answer":    {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.FrontLane = false }},
		"another person's":               {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Human = false }},
		"another owner's computer":       {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.ShareTurnToken = "t" }},
		"with a picture":                 {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["images"] = []any{"i"} }},
		"a reply to a card":              {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["approval_reply_to"] = "ix" }},
		"sent at once by the owner":      {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["steer"] = true }},
		"shared from another app":        {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["via"] = "share" }},
		"a command":                      {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["text"] = "/compact" }},
		"said on a call":                 {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["client_msg_id"] = "voice-1" }},
		"a message with no id to go by":  {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { delete(p.Params, "client_msg_id") }},
		"a queue the owner asked for":    {module: answers(), taken: true, counted: "answer model", change: func(_ *world, p *assistantwire.SendParams) { p.Params["steer"] = false }},
		"a picked model for the message": {module: answers(), change: func(_ *world, p *assistantwire.SendParams) { p.Params["model"] = "other" }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, p := newWorld(newStore(), tc.module, map[string]assistantwire.FrontLaneAnswer{}), message("m1", "How many are left?")
				if tc.change != nil {
					tc.change(w, &p)
				}
				start := time.Now()
				taken, err := w.lane.Take(t.Context(), p)
				if err != nil || taken != tc.taken {
					t.Fatalf("taken = %v, %v; want %v", taken, err, tc.taken)
				}
				if took := time.Since(start); took > decideWithin+answerWithin {
					t.Errorf("the message was kept for %s", took)
				}
				if (len(w.shown) == 1) != tc.taken {
					t.Errorf("shown: %v", w.shown)
				}
				if steers, _ := p.Params[interjects].(bool); steers != tc.steers {
					t.Errorf("into the running turn: %v", steers)
				}
				if got := strings.Join(w.counted, ","); got != tc.counted {
					t.Errorf("counted %q, want %q", got, tc.counted)
				}
			})
		})
	}
}

// Whatever happens between the claim and the answer to the sender, a second try of a message goes where the first one
// did, without deciding again.
func TestRetryKeepsTheClaim(t *testing.T) {
	t.Run("answered, and the sender never heard", func(t *testing.T) {
		st, shown := newStore(), map[string]assistantwire.FrontLaneAnswer{}
		st.lost = true
		first := newWorld(st, &module{outcome: modapi.OwnerMessageAnswer, answer: "Two left."}, shown)
		if taken, err := first.lane.Take(t.Context(), message("m1", "How many?")); taken || err == nil {
			t.Fatalf("an unknown claim was reported as %v, %v", taken, err)
		}
		// The manager restarted, and would now decide otherwise. The conversation is idle and the app is an older one.
		m := &module{outcome: modapi.OwnerMessageMain}
		second := newWorld(st, m, shown)
		second.works = false
		p := message("m1", "How many?")
		p.FrontLane = false
		for range 2 {
			if taken, err := second.lane.Take(t.Context(), p); !taken || err != nil {
				t.Fatalf("the retry was delivered as well: %v, %v", taken, err)
			}
		}
		if m.asked != 0 || len(shown) != 1 {
			t.Errorf("asked again %d times, %d answers shown", m.asked, len(shown))
		}
	})
	for name, works := range map[string]bool{"went to the working conversation": true, "went to the idle conversation": false} {
		t.Run(name, func(t *testing.T) {
			st, shown := newStore(), map[string]assistantwire.FrontLaneAnswer{}
			first := newWorld(st, &module{outcome: modapi.OwnerMessageMain}, shown)
			first.works = works
			if taken, err := first.lane.Take(t.Context(), message("m1", "How many?")); taken || err != nil {
				t.Fatal(taken, err)
			}
			second := newWorld(st, &module{outcome: modapi.OwnerMessageAnswer, answer: "Two left."}, shown)
			if taken, err := second.lane.Take(t.Context(), message("m1", "How many?")); taken || err != nil || len(shown) != 0 {
				t.Errorf("the retry was answered as well: %v, %v", taken, err)
			}
		})
	}
	t.Run("two at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st, shown := newStore(), map[string]assistantwire.FrontLaneAnswer{}
			yes := newWorld(st, &module{outcome: modapi.OwnerMessageAnswer, answer: "a", writing: time.Second}, shown)
			no := newWorld(st, &module{outcome: modapi.OwnerMessageMain, routing: time.Second}, shown)
			var taken [2]bool
			var wg sync.WaitGroup
			for i, w := range []*world{yes, no} {
				wg.Go(func() { taken[i], _ = w.lane.Take(t.Context(), message("m1", "How many?")) })
			}
			wg.Wait()
			if taken[0] != taken[1] || (len(shown) == 1) != taken[0] {
				t.Errorf("one message went two ways: %v, %d shown", taken, len(shown))
			}
		})
	})
}

// A correction stays the conversation's, and goes into the running turn with every try of the moment it is about.
func TestCorrectionAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, shown := newStore(), map[string]assistantwire.FrontLaneAnswer{}
		st.lost = true
		if taken, err := newWorld(st, &module{outcome: modapi.OwnerMessageSteer}, shown).lane.Take(t.Context(), message("m1", "Only the first page")); taken || err == nil {
			t.Fatalf("an unknown claim was reported as %v, %v", taken, err)
		}
		for _, tc := range []struct {
			after  time.Duration
			steers bool
		}{{0, true}, {30 * time.Second, true}, {time.Minute, false}} {
			<-time.After(tc.after)
			again, m := message("m1", "Only the first page"), &module{outcome: modapi.OwnerMessageAnswer, answer: "a"}
			w := newWorld(st, m, shown)
			w.works = false // a manager that restarted, and a turn that ended
			taken, err := w.lane.Take(t.Context(), again)
			if steers, _ := again.Params[interjects].(bool); err != nil || taken || steers != tc.steers || m.asked != 0 || len(shown) != 0 {
				t.Errorf("after %s more: taken %v, into the running turn %v, asked %d times, shown %v (%v)", tc.after, taken, steers, m.asked, shown, err)
			}
		}
	})
}

// A claim that cannot be read or written sends the message nowhere.
func TestNoClaimNoDelivery(t *testing.T) {
	st := newStore()
	st.broken = errors.New("database away")
	w := newWorld(st, &module{outcome: modapi.OwnerMessageAnswer, answer: "a"}, map[string]assistantwire.FrontLaneAnswer{})
	if taken, err := w.lane.Take(t.Context(), message("m1", "How many?")); taken || err == nil || len(w.shown) != 0 {
		t.Errorf("taken = %v, %v, %d shown", taken, err, len(w.shown))
	}
}

// Messages that go to the conversation keep their order, whatever each decision takes. An answer waits for nobody.
func TestTakeKeepsTheOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, shown := newStore(), map[string]assistantwire.FrontLaneAnswer{}
		slow := newWorld(st, &module{outcome: modapi.OwnerMessageMain, routing: time.Second}, shown).lane
		quick, answers := slow, slow
		quick.router = &module{outcome: modapi.OwnerMessageMain}
		answers.router = &module{outcome: modapi.OwnerMessageAnswer, answer: "a"}
		picture := message("m4", "")
		picture.Params["images"] = []any{"i"}
		var wg sync.WaitGroup
		start := time.Now()
		for _, s := range []struct {
			lane  Lane
			p     assistantwire.SendParams
			waits time.Duration
		}{
			{slow, message("m1", "one"), time.Second},
			{quick, message("m2", "two"), time.Second},
			{answers, message("m3", "three"), 0},
			{slow, picture, time.Second},
			{slow, message("m5", "one too many to decide about"), time.Second},
		} {
			wg.Go(func() {
				if _, err := s.lane.Take(t.Context(), s.p); err != nil {
					t.Error(err)
				}
				if took := time.Since(start); took != s.waits {
					t.Errorf("%v took %s, want %s", s.p.Params["text"], took, s.waits)
				}
			})
			synctest.Wait()
		}
		wg.Wait()
	})
}

func TestTellAndRecover(t *testing.T) {
	st, shown := newStore(), map[string]assistantwire.FrontLaneAnswer{}
	w := newWorld(st, &module{outcome: modapi.OwnerMessageAnswer, answer: "Two left."}, shown)
	if _, err := w.lane.Take(t.Context(), message("m1", "How many?")); err != nil {
		t.Fatal(err)
	}
	tell := func(id, text string) string {
		t.Helper()
		params := map[string]any{"client_msg_id": id, "text": text}
		if err := Tell(t.Context(), st, w.desk.title, "main", params); err != nil {
			t.Fatal(err)
		}
		return params["text"].(string)
	}
	if got := tell("c", "/compact"); got != "/compact" {
		t.Errorf("a command carries %q", got)
	}
	first := tell("m2", "Start the next one")
	if !strings.Contains(first, "How many?") || !strings.Contains(first, "Two left.") || !strings.HasSuffix(first, "\nStart the next one") {
		t.Errorf("told %q", first)
	}
	if got := tell("m2", "Start the next one"); got != first {
		t.Errorf("the retry was told %q", got)
	}
	if got := tell("m3", "And this"); got != "And this" {
		t.Errorf("told twice: %q", got)
	}
	clear(shown) // the manager stopped after the claim
	for range 2 {
		if err := w.lane.Recover(t.Context(), "main"); err != nil || len(shown) != 1 {
			t.Errorf("recovered %d answers, %v", len(shown), err)
		}
	}
}
