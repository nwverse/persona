package voice

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Who takes a task of a call bound to the main conversation (#52331): the hub's front lane, which decides the same about
// a typed message, may name the direction lead it belongs to. The task then goes to that lead as it would in a call bound
// to it, and its run is followed there. The hub only decides: the call sends, once, with the access it has anyway.

// laneWait is how long the call waits for that decision. The hub takes 2 s at most; without one the task goes to the
// bound conversation.
var laneWait = 3 * time.Second

// titleMost is how much of a lead's title is said, in characters.
const titleMost = 60

// lead is where a run goes instead of the bound conversation, and what the model calls it.
type lead struct {
	at    linkKey
	title string
}

// frontLane asks who takes text, said to conversation id. false: that conversation, as from a hub that does not know the
// question.
func (h *hubClient) frontLane(ctx context.Context, id, text string) (linkKey, bool, error) {
	var out struct {
		Outcome   string `json:"outcome"`
		Lead      string `json:"lead"`
		MachineID string `json:"machine_id"`
	}
	err := h.call(ctx, http.MethodPost, "/api/v1/assistant/conversations/"+url.PathEscape(id)+"/front-lane", map[string]any{"text": text}, &out)
	return linkKey{out.MachineID, out.Lead}, err == nil && out.Outcome == "route" && out.Lead != "" && out.MachineID != "", err
}

// redirect sends r to the lead its task belongs to, if any, before its first send. It asks once: a resend goes where the
// run went, since a send in doubt may have arrived there.
func (t *tracker) redirect(ctx context.Context, r *voiceRun) {
	c, text := t.c, strings.TrimSpace(r.ask)
	r.ask = ""
	if text == "" || c.meeting != nil || c.target.Kind != "main" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, laneWait)
	defer cancel()
	began := time.Now()
	at, ok, err := c.pl.hub.frontLane(ctx, c.target.SessionID, text)
	if !ok {
		c.logf("run %s: for the bound conversation (front lane: %s in %v)", r.ID, hubOutcome(err), logDur(time.Since(began)))
		return
	}
	sess, err := c.pl.hub.session(ctx, at.machine, at.session)
	if err != nil || sess == nil || !sendable(sess) {
		c.logf("run %s: its lead is not there (%s): for the bound conversation", r.ID, hubOutcome(err))
		return
	}
	r.lead = &lead{at: at, title: cmp.Or(clipRunes(oneLine(sess.Title), titleMost), agentLabel(sess))}
	r.MachineID, r.SessionID = at.machine, at.session
	c.pl.leads.keep(r.ID, r.lead)
	c.logf("run %s: for the lead %s/%s (front lane, in %v)", r.ID, at.machine, at.session, logDur(time.Since(began)))
}

// to is what the model calls the conversation r is in: "" the main one.
func (r *voiceRun) to(t *tracker) string {
	if r.lead != nil {
		return r.lead.title
	}
	return t.c.target.to()
}

// leadRuns are the latest runs that went to a lead, by id: a call the app picks up again hands its runs back without
// saying where they went.
type leadRuns struct {
	mu   sync.Mutex
	ids  []string
	runs map[string]*lead
}

// leadRunsMost is how many of them are kept.
const leadRunsMost = 64

func (l *leadRuns) keep(id string, to *lead) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.runs == nil {
		l.runs = map[string]*lead{}
	}
	if len(l.ids) >= leadRunsMost {
		delete(l.runs, l.ids[0])
		l.ids = slices.Delete(l.ids, 0, 1)
	}
	l.ids, l.runs[id] = append(l.ids, id), to
}

func (l *leadRuns) of(id string) *lead {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.runs[id]
}
