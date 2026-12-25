package orcarttest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Queue is one of the fake's chats as far as its messages go: the turn its agent runs and what waits behind it. It
// answers the way Orca 1.4.322 does (seen on an isolated runtime with a stand-in agent, #41192):
//
//   - a message sent while a turn runs waits, and the turn's end starts the first waiting one;
//   - one sent for the running turn waits too, until the agent takes it into the turn (steering "inject") or the turn ends;
//   - a stop pauses the queue; any message that goes in after it has the rest go on;
//   - a message on its way to the agent is a pending submission, and in the journal the moment it leaves the queue. Orca
//     holds it until the agent is ready for it (a running turn that takes none, an agent that starts), and a stop then
//     puts it back in the queue. A turn that ends before the agent read it leaves it to start the next.
type Queue struct {
	mu       sync.Mutex
	steering string
	changed  func()
	working  bool
	paused   bool
	slow     bool   // a message on its way to the agent arrives only with Arrive
	holds    bool   // and Orca holds it meanwhile
	lags     bool   // the chat's row says done while a message is on its way
	prompt   string // the request the turn waits on
	turn     string // the latest turn's state ("": none yet), and when it began
	began    int
	cards    []card
	onTheWay []card
	got      []card
	revision int // how many changes there were: the time, as far as this goes
}

type card struct {
	id         string
	body       map[string]any
	steers     bool
	unattended bool
	direct     bool // it was never in the queue
	takenAt    int  // when it went on its way to the agent
	held       bool // Orca still has it then
}

// words are the card's text, a picture as its path.
func (c card) words() string {
	var out []string
	for _, b := range c.body["blocks"].([]any) {
		b := b.(map[string]any)
		for _, k := range []string{"text", "path"} {
			if s, ok := b[k].(string); ok {
				out = append(out, s)
			}
		}
	}
	return strings.Join(out, " ")
}

// NewQueue is a chat at rest whose options report steering ("inject" or "queue"; "" says nothing, as an Orca before
// 1.4.290). changed runs after each change.
func NewQueue(steering string, changed func()) *Queue {
	return &Queue{steering: steering, changed: changed}
}

// AnswerQueues has the fake answer sends, stops and queue changes for the chats of queues, by session id.
func (f *Fake) AnswerQueues(queues map[string]*Queue) {
	for method, do := range map[string]func(q *Queue, op string, p map[string]any) (value any, refused string){
		"agentSession.send": (*Queue).send, "agentSession.cancel": (*Queue).stop, "agentSession.queuedMessageDelete": (*Queue).drop,
		"agentSession.queuedMessageMove": (*Queue).move, "agentSession.queuedMessageSend": (*Queue).sendNow,
	} {
		f.Handle(method, func(p map[string]any) any {
			env := p["envelope"].(map[string]any)
			q := queues[env["sessionId"].(string)]
			if q == nil {
				return Fail{"agent_session_identity_required"}
			}
			var value any
			refused := ""
			q.do(func() { value, refused = do(q, env["clientOperationId"].(string), p) })
			if refused != "" {
				return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_operation_invalid", "message": refused}}
			}
			return map[string]any{"ok": true, "replayed": false, "value": value}
		})
	}
}

// do makes a change and tells the test's side of it.
func (q *Queue) do(change func()) {
	q.mu.Lock()
	change()
	q.revision++
	q.mu.Unlock()
	if q.changed != nil {
		q.changed()
	}
}

func find(cards []card, id string) int {
	return slices.IndexFunc(cards, func(c card) bool { return c.id == id })
}

func submission(op string, c card) any {
	return map[string]any{"clientMessageId": op, "submission": map[string]any{"clientMessageId": op, "queuedMessageId": c.id, "dispatchState": "pending"}}
}

// hand gives a card to the agent: at once, or on its way until Arrive (held: until the running turn ends).
func (q *Queue) hand(c card, held bool) {
	c.takenAt, c.held = q.revision, held || q.holds
	q.onTheWay = append(q.onTheWay, c)
	if !c.held && !q.slow {
		q.arrive()
	}
}

// arrive has the agent read what is on its way: in the running turn, or as the next one's first message.
func (q *Queue) arrive() {
	if len(q.onTheWay) > 0 && q.turn != "running" {
		q.turn, q.began = "running", q.revision
	}
	q.got, q.onTheWay = append(q.got, q.onTheWay...), nil
}

func (q *Queue) send(op string, p map[string]any) (any, string) {
	if find(q.got, op) >= 0 || find(q.onTheWay, op) >= 0 {
		return submission(op, card{}), ""
	}
	i := find(q.cards, op)
	if i < 0 {
		c := card{id: op, body: p["body"].(map[string]any), steers: p["delivery"] == nil}
		if !q.working {
			q.working, q.paused, c.direct = true, false, true
			q.hand(c, false)
			return submission(op, card{}), ""
		}
		i = len(q.cards)
		if c.steers && q.steering == "inject" && q.prompt == "" {
			q.hand(c, false)
		} else {
			q.cards = append(q.cards, c)
		}
	}
	// A message for the running turn is filed in the queue first, so this is the answer also when it went on at once.
	return map[string]any{"clientMessageId": op, "queued": map[string]any{"messageId": op, "position": i + 1, "state": "waiting"}}, ""
}

func (q *Queue) stop(string, map[string]any) (any, string) {
	was := q.working
	if was {
		q.working, q.turn, q.prompt, q.paused = false, "interrupted", "", true
		var back []card
		for _, c := range q.onTheWay {
			if c.held {
				back = append(back, c)
			} else {
				q.got = append(q.got, c)
			}
		}
		q.cards, q.onTheWay = append(back, q.cards...), nil
	}
	return map[string]any{"cancelled": was}, ""
}

func (q *Queue) drop(_ string, p map[string]any) (any, string) {
	id := p["messageId"].(string)
	if i := find(q.cards, id); i >= 0 {
		q.cards = slices.Delete(slices.Clone(q.cards), i, i+1)
		return map[string]any{"deleted": true, "messageId": id}, ""
	}
	disposition := "missing"
	if find(q.got, id) >= 0 || find(q.onTheWay, id) >= 0 {
		disposition = "dispatched"
	}
	return map[string]any{"deleted": false, "messageId": id, "disposition": disposition}, ""
}

func (q *Queue) move(_ string, p map[string]any) (any, string) {
	id := p["messageId"].(string)
	answer := func(status string) (any, string) { return map[string]any{"messageId": id, "status": status}, "" }
	i := find(q.cards, id)
	if i < 0 {
		return answer("gone")
	}
	c := q.cards[i]
	rest := slices.Delete(slices.Clone(q.cards), i, i+1)
	at := len(rest) // beforeMessageId null: the end
	if before, ok := p["beforeMessageId"].(string); ok {
		at = find(rest, before)
	} else if after, ok := p["afterMessageId"].(string); ok {
		if at = find(rest, after); at >= 0 {
			at++
		}
	}
	if at < 0 {
		return answer("stale")
	}
	q.cards = slices.Insert(rest, at, c)
	return answer("moved")
}

func (q *Queue) sendNow(op string, p map[string]any) (any, string) {
	id := p["messageId"].(string)
	i := find(q.cards, id)
	switch {
	case q.prompt != "":
		return nil, "Answer the pending request before sending this message."
	case i < 0 && (find(q.got, id) >= 0 || find(q.onTheWay, id) >= 0):
		return submission(op, card{id: id}), ""
	case i < 0:
		return nil, "No queued message by that id."
	}
	c := q.cards[i]
	q.cards = slices.Delete(slices.Clone(q.cards), i, i+1)
	if q.working && q.steering == "queue" {
		q.hand(c, true)
	} else {
		q.working, q.paused = true, false
		q.hand(c, false)
	}
	return submission(op, c), ""
}

// Run starts a turn, as a prompt written in Orca's own window does.
func (q *Queue) Run() { q.do(func() { q.working, q.turn, q.began = true, "running", q.revision }) }

// End ends the running turn: the first waiting message starts the next one, unless the queue is paused.
func (q *Queue) End() {
	q.do(func() {
		q.working, q.turn, q.prompt = len(q.onTheWay) > 0, "completed", ""
		for i := range q.onTheWay { // what Orca held for the turn's end
			q.onTheWay[i].held = q.holds
		}
		switch {
		case q.working && !q.slow:
			q.arrive()
		case !q.working && !q.paused && len(q.cards) > 0:
			c := q.cards[0]
			q.cards, q.working = q.cards[1:], true
			q.hand(c, false)
		}
	})
}

// Slow has the messages Orca hands on arrive at the agent only with Arrive; Hold has Orca keep them until then, as while
// the agent starts; Lag has the chat's row say done meanwhile, as Orca's does for a moment between two turns.
func (q *Queue) Slow() { q.do(func() { q.slow = true }) }
func (q *Queue) Hold() { q.do(func() { q.slow, q.holds = true, true }) }
func (q *Queue) Lag()  { q.do(func() { q.lags = true }) }

// Arrive has the agent read what is on its way to it.
func (q *Queue) Arrive() { q.do(q.arrive) }

// Ask starts a turn that waits on a request the user has to answer.
func (q *Queue) Ask(id string) {
	q.do(func() { q.working, q.turn, q.began, q.prompt = true, "running", q.revision, id })
}

// Type is a message a person queues in Orca's own window, under id; Mail one no person typed (another agent's).
func (q *Queue) Type(id, text string, pictures ...string) { q.file(id, text, pictures, false) }
func (q *Queue) Mail(id, text string)                     { q.file(id, text, nil, true) }

// Withdraw is a waiting message a person takes out in Orca's own window.
func (q *Queue) Withdraw(id string) { q.do(func() { q.drop("", map[string]any{"messageId": id}) }) }

func (q *Queue) file(id, text string, pictures []string, unattended bool) {
	var blocks []any
	if text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, p := range pictures {
		blocks = append(blocks, map[string]any{"type": "image-ref", "path": p})
	}
	body := map[string]any{"kind": "message", "role": "user", "blocks": blocks, "typedBy": map[string]any{"by": "person", "deviceId": "desktop"}}
	if unattended {
		delete(body, "typedBy")
		body["from"] = map[string]any{"kind": "agent", "senders": []any{map[string]any{"name": "Worker", "agent": "codex"}}}
	}
	q.do(func() { q.cards = append(q.cards, card{id: id, body: body, unattended: unattended}) })
}

// Working reports whether a turn runs, RowWorks whether the chat's row says so, Revision how often the chat changed.
func (q *Queue) Working() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.working
}

func (q *Queue) RowWorks() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.working && !(q.lags && len(q.onTheWay) > 0)
}

func (q *Queue) Revision() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.revision
}

// Waiting are the words of the messages that wait, Got of those the agent got, each in order.
func (q *Queue) Waiting() []string { return q.words(func() []card { return q.cards }) }
func (q *Queue) Got() []string     { return q.words(func() []card { return q.got }) }

func (q *Queue) words(of func() []card) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []string{}
	for _, c := range of() {
		out = append(out, c.words())
	}
	return out
}

// Options adds the chat's steering to an agentSession.options answer.
func (q *Queue) Options(options map[string]any) map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.steering != "" {
		options["steering"] = q.steering
	}
	return options
}

// Page adds to an agentSession.history page what Orca says there of the chat's turn and queue, and the journal rows of
// the messages that left the queue.
func (q *Queue) Page(page map[string]any) map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	at := func(change int) int { return 1793850000000 + change }
	cards, pending, prompts, items := []any{}, []any{}, []any{}, []any{}
	for i, c := range q.cards {
		m := map[string]any{"messageId": c.id, "position": i + 1, "body": c.body, "state": "waiting", "queuePaused": q.paused}
		if c.unattended {
			m["unattended"] = true
		}
		if c.steers {
			m["steers"] = true
		}
		if i == 0 && len(q.cards) > 1 {
			m["batchRevision"] = fmt.Sprintf("%064x", q.revision)
		}
		cards = append(cards, m)
	}
	for _, c := range q.onTheWay {
		s := map[string]any{"clientMessageId": "sent-" + c.id, "queuedMessageId": c.id, "dispatchState": "pending",
			"submittedAt": at(c.takenAt), "handoverRecorded": true, "handedOverAt": at(c.takenAt), "origin": "client"}
		if c.held {
			delete(s, "handedOverAt")
		}
		if c.direct {
			delete(s, "queuedMessageId")
		}
		pending = append(pending, s)
	}
	if q.prompt != "" {
		prompts = append(prompts, q.prompt)
	}
	for i, c := range slices.Concat(q.got, q.onTheWay) {
		items = append(items, map[string]any{"itemId": "orca:" + c.id, "revision": 1, "sequence": i + 1, "observedAt": at(i), "body": c.body})
	}
	page["working"], page["actionablePromptIds"], page["submissions"] = q.working, prompts, pending
	page["queuedMessages"], page["queuePause"], page["nextQueuedMessageId"], page["latestTurn"] = cards, nil, nil, nil
	if q.turn != "" {
		page["latestTurn"] = map[string]any{"itemId": "turn", "observedAt": at(q.began), "turn": map[string]any{"turnId": "turn", "state": q.turn, "startedAt": at(q.began)}}
	}
	if q.paused && len(q.cards) > 0 {
		page["queuePause"] = map[string]any{"reason": "stopped"}
	}
	page["items"], page["liveCursor"] = items, map[string]any{"epoch": page["epoch"], "sequence": len(items)}
	return page
}
