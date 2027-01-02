package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexLine is an assistant conversation on a Codex thread that runs its queue as Codex does.
type codexLine struct {
	thread *codexapptest.Thread
	cx     *CodexConn
	agent  string
	mode   string
	sent   int
	asked  []string
	// faults is what becomes of the next request of a method: refused, lost (done, but nobody hears so), dropped, for one
	// that starts a turn, over (the turns end before the answer is read), or during a turn stopped or ended: so it was by
	// the time the request arrived, and the node hears it with the answer.
	faults map[string]string
}

var errCodexGone = errors.New("the app-server is gone")

// startCodexLine's conversation was stopped while these messages waited.
func startCodexLine(agent string, waiting ...string) *codexLine {
	l := &codexLine{thread: codexapptest.NewThread("turn-1"), agent: agent, faults: map[string]string{}}
	l.connects()
	for i, text := range waiting {
		if err := l.cx.queueInput(context.Background(), "thread", fmt.Sprintf("old-%d", i), textInput(text)); err != nil {
			panic(err)
		}
	}
	l.stops()
	l.asked = nil
	return l
}

func textInput(text string) []map[string]any { return []map[string]any{{"type": "text", "text": text}} }

// connects gives the thread to a process of its own, as a restart does.
func (l *codexLine) connects() {
	p := NewProcess(agentexec.ProcessStart{Agent: l.agent}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	l.cx = NewCodexConn(p, agentexec.CodexLink{Thread: "thread", Turn: l.thread.Turn()}, nil)
	l.cx.writeMessage = l.hears
}

func (l *codexLine) hears(frame []byte) error {
	var request agentexec.CodexMessage
	if err := json.Unmarshal(frame, &request); err != nil {
		return err
	}
	method := request.Method
	l.asked = append(l.asked, method)
	fault := l.faults[method]
	delete(l.faults, method)
	reply := map[string]any{"id": json.RawMessage(request.ID)}
	var told []codexapptest.Told
	if status := map[string]string{"stopped": "interrupted", "ended": "completed"}[fault]; status != "" {
		l.ends(status)
	}
	switch fault {
	case "dropped":
		return errCodexGone
	case "refused":
		reply["error"] = nodekit.CodexError{Code: -32600, Message: "no"}
	default:
		var refused *nodekit.CodexError
		if reply["result"], refused, told, _ = l.thread.Answer(method, json.RawMessage(request.Params)); refused != nil {
			reply["error"] = refused
		}
		if method == "mcpServerStatus/list" {
			reply["result"] = map[string]any{"data": []any{map[string]any{"name": "persona", "tools": map[string]any{"kb_search": 1}}}}
		}
	}
	if fault == "lost" {
		l.hearsOf(told)
		return errCodexGone
	}
	raw, _ := json.Marshal(reply)
	var message agentexec.CodexMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return err
	}
	l.cx.Receive(message)
	l.hearsOf(told)
	for fault == "over" && l.thread.Turn() != "" {
		l.ends("failed")
	}
	return nil
}

func (l *codexLine) hearsOf(told []codexapptest.Told) {
	for _, one := range told {
		turn, _ := one.Params["turn"].(map[string]any)
		id, _ := turn["id"].(string)
		switch one.Method {
		case "turn/started":
			l.cx.TurnStarted("thread", id)
			l.cx.p.QueuedTurnStarted()
		case "turn/completed":
			l.cx.TurnEnded(id)
			l.cx.p.turnNotDelivered()
		}
	}
}

func (l *codexLine) ends(status string) { l.hearsOf(l.thread.Ends(status)) }

func (l *codexLine) stops() {
	if err := l.cx.Interrupt(context.Background()); err != nil {
		panic(err)
	}
}

// runs lets every turn end well until none is left.
func (l *codexLine) runs() {
	for l.thread.Turn() != "" {
		l.ends("completed")
	}
}

// carries is how the line's messages go: as the owner's ordinary ones.
func (l *codexLine) carries() codexCarrier {
	l.sent++
	return codexCarrier{effects: plainEffects{l.mode}, trace: fmt.Sprintf("new-%d", l.sent)}
}

func (l *codexLine) sends(ctx context.Context, c codexCarrier, text string) (agentexec.SendOutcome, error) {
	answer, err := c.send(ctx, Target{bound: &boundTo{ref: RefTo(l.cx.p)}}, agentexec.SendRequest{Delivery: agentexec.Delivery{Text: text}})
	return answer.Outcome, err
}

func (l *codexLine) took() string {
	var words []string
	for _, one := range l.thread.Took() {
		words = append(words, one.Words)
	}
	return strings.Join(words, " ")
}

func (l *codexLine) waits() string {
	var words []string
	for _, one := range l.thread.Waiting() {
		words = append(words, codexapptest.Words(one.Input))
	}
	return strings.Join(words, " ")
}

func (l *codexLine) busy() bool {
	l.cx.p.mu.Lock()
	defer l.cx.p.mu.Unlock()
	return l.cx.p.busy
}

func (l *codexLine) has(t interface {
	Helper()
	Errorf(string, ...any)
}, took, waits string) {
	t.Helper()
	if l.took() != took || l.waits() != waits {
		t.Errorf("turns took %q and %q waits, want %q and %q", l.took(), l.waits(), took, waits)
	}
	if turn := l.thread.Turn(); l.cx.Turn() != turn || l.busy() != (turn != "") {
		t.Errorf("the conversation is on turn %q, busy %v, and Codex on %q", l.cx.Turn(), l.busy(), turn)
	}
}

// plainEffects changes nothing outside the process, and has turns run in mode.
type plainEffects struct{ mode string }

func (plainEffects) TurnBegins(*Process) {}
func (plainEffects) StageImages(_ *Process, text string, _ []proto.Image) (string, []string, error) {
	return text, nil, nil
}
func (e plainEffects) AdmitTurn(context.Context, *CodexConn, string, codex.ThreadPermissions, modelswitch.Execution) (CodexGrant, error) {
	return NewCodexGrant(e.mode, false, true), nil
}
func (plainEffects) GrantStart(context.Context, *CodexConn, CodexGrant) (string, json.RawMessage, error) {
	return "", nil, nil
}
func (plainEffects) Enqueued(*CodexConn, string, string) {}
func (plainEffects) Started(*Process, time.Time, string) {}

// supervisionWords are what the manager's supervision looks like in the queue.
var supervisionWords = prompts.RelayMessageText("look after it", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-1")

// A message sent after a Stop goes behind those the Stop left waiting, and each runs once in the order they were sent.
func TestCodexStoppedQueueRunsInOrder(t *testing.T) {
	l := startCodexLine("codex", "A1", "A2")
	l.has(t, "", "A1 A2")
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendQueued {
		t.Fatalf("B: %v, %v", how, err)
	}
	l.has(t, "A1", "A2 B")
	waits := l.carries()
	waits.queue = true
	if how, err := l.sends(sessionassistant.WithInterject(t.Context(), false), waits, "C"); err != nil || how != agentexec.SendQueued {
		t.Fatalf("C: %v, %v", how, err)
	}
	l.runs()
	l.has(t, "A1 A2 B C", "")

	// Nothing waits any more: the next message has a turn of its own at once.
	if how, err := l.sends(t.Context(), l.carries(), "D"); err != nil || how != agentexec.SendDelivered {
		t.Fatalf("D: %v, %v", how, err)
	}
	l.has(t, "A1 A2 B C D", "")
}

// A Stop holds what still waits again, for the process that resumes the thread too, until the owner sends the next message.
func TestCodexStoppedQueueStaysStopped(t *testing.T) {
	l := startCodexLine("codex", "A1", "A2")
	if _, err := l.sends(t.Context(), l.carries(), "B"); err != nil {
		t.Fatal(err)
	}
	l.stops()
	l.has(t, "A1", "A2 B")
	l.connects()
	l.has(t, "A1", "A2 B")
	if _, err := l.sends(t.Context(), l.carries(), "C"); err != nil {
		t.Fatal(err)
	}
	l.has(t, "A1 A2", "B C")
	l.runs()
	l.has(t, "A1 A2 B C", "")
}

// What is not the owner's ordinary message does not set a stopped queue going, or does not wait behind it.
func TestCodexStoppedQueueIsTheOwners(t *testing.T) {
	plain := func(ctx context.Context) context.Context { return ctx }
	from := func(kind string) func(context.Context) context.Context {
		return func(ctx context.Context) context.Context {
			return sessionassistant.WithSource(ctx, &proto.MessageSource{Kind: kind})
		}
	}
	for name, tc := range map[string]struct {
		ctx  func(context.Context) context.Context
		as   func(*codexCarrier)
		text string
	}{
		"supervision":          {ctx: from(proto.SourceSupervision), as: func(c *codexCarrier) { c.background = true }, text: "S"},
		"a notice":             {ctx: from(proto.SourceNotice), text: "S"},
		"another conversation": {ctx: from(proto.SourceConversation), text: "S"},
		"written as Persona":   {ctx: plain, text: "<persona-answer-again />\ngo on"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startCodexLine("codex", "A")
			c := l.carries()
			if tc.as != nil {
				tc.as(&c)
			}
			_, err := l.sends(tc.ctx(t.Context()), c, tc.text)
			if codeOf(err) != assistantwire.CodeConversationBusy || sessionexec.MaybeDelivered(err) {
				t.Errorf("refused with %v", err)
			}
			l.has(t, "", "A")
		})
	}
	for name, tc := range map[string]struct {
		ctx func(context.Context) context.Context
		as  func(*codexCarrier)
	}{
		"asked to go in at once": {ctx: func(ctx context.Context) context.Context { return sessionassistant.WithInterject(ctx, true) }},
		"an answer to Codex":     {ctx: plain, as: func(c *codexCarrier) { c.answer = true }},
		"a recovery's resend":    {ctx: plain, as: func(c *codexCarrier) { c.chain = &Recovery{} }},
	} {
		t.Run(name, func(t *testing.T) {
			l := startCodexLine("codex", "A")
			c := l.carries()
			if tc.as != nil {
				tc.as(&c)
			}
			if how, err := l.sends(tc.ctx(t.Context()), c, "B"); err != nil || how != agentexec.SendDelivered {
				t.Fatalf("%v, %v", how, err)
			}
			if l.took() != "B" || l.waits() != "A" || slices.Contains(l.asked, "thread/queue/list") {
				t.Errorf("turns took %q, %q waits, asked %v", l.took(), l.waits(), l.asked)
			}
		})
	}
}

// While a message of the owner's waits behind a turn, the next one that does not say how to go waits behind it: that is how
// the apps send it, and show it. Before, it joined the turn and went ahead.
func TestCodexQueuedMessageIsNotOvertaken(t *testing.T) {
	type sent struct {
		ctx context.Context
		c   codexCarrier
	}
	from := func(kind string) func(*sent) {
		return func(s *sent) { s.ctx = sessionassistant.WithSource(s.ctx, &proto.MessageSource{Kind: kind}) }
	}
	for name, tc := range map[string]struct {
		agent   string
		waiting []string
		as      func(*sent)
		fault   string // of the queue's reading
		how     agentexec.SendOutcome
		waits   string
		unasked bool // the queue is not read for it
		fails   bool
	}{
		"an ordinary one":             {waiting: []string{"A"}, how: agentexec.SendQueued, waits: "A B"},
		"behind two":                  {waiting: []string{"A1", "A2"}, how: agentexec.SendQueued, waits: "A1 A2 B"},
		"none waits":                  {how: agentexec.SendDelivered},
		"only supervision waits":      {waiting: []string{supervisionWords}, how: agentexec.SendDelivered, waits: supervisionWords},
		"a Codex without a queue":     {waiting: []string{"A"}, fault: "refused", how: agentexec.SendDelivered, waits: "A"},
		"the queue cannot be read":    {waiting: []string{"A"}, fault: "lost", waits: "A", fails: true},
		"another app-server":          {agent: "trae", waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true},
		"asked to go in at once":      {waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true, as: func(s *sent) { s.ctx = sessionassistant.WithInterject(s.ctx, true) }},
		"an answer to Codex":          {waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true, as: func(s *sent) { s.c.answer = true }},
		"a recovery's resend":         {waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true, as: func(s *sent) { s.c.chain = &Recovery{} }},
		"a notice":                    {waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true, as: from(proto.SourceNotice)},
		"from another conversation":   {waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true, as: from(proto.SourceConversation)},
		"supervision, as it was sent": {waiting: []string{"A"}, how: agentexec.SendDelivered, waits: "A", unasked: true, as: func(s *sent) { s.c.background = true }},
	} {
		t.Run(name, func(t *testing.T) {
			l := startCodexLine(cmp.Or(tc.agent, "codex"), tc.waiting...)
			// The turn that runs is one the owner had go ahead.
			if _, err := l.sends(sessionassistant.WithInterject(t.Context(), true), l.carries(), "now"); err != nil {
				t.Fatal(err)
			}
			l.asked = nil
			if tc.fault != "" {
				l.faults["thread/queue/list"] = tc.fault
			}
			one := sent{t.Context(), l.carries()}
			if tc.as != nil {
				tc.as(&one)
			}
			how, err := l.sends(one.ctx, one.c, "B")
			if (err != nil) != tc.fails || err == nil && how != tc.how {
				t.Errorf("sent as %v, %v, want %v", how, err, tc.how)
			}
			if slices.Contains(l.asked, "thread/queue/list") == tc.unasked {
				t.Errorf("asked %v", l.asked)
			}
			took, joined := "now", slices.Contains(l.asked, "turn/steer")
			if joined {
				took = "now B"
			}
			l.has(t, took, tc.waits)
			if joined != (tc.how == agentexec.SendDelivered && !tc.fails) {
				t.Errorf("joined the turn: %v, asked %v", joined, l.asked)
			}
		})
	}
}

// A turn can be over by the time the next message is put behind it, and the node hears so only then. Stopped, the queue goes
// on with the message as after any Stop; ended by itself, Codex has gone on already. Persona's own message starts nothing.
func TestCodexQueueWhoseTurnIsOverMeanwhile(t *testing.T) {
	for name, tc := range map[string]struct {
		over        string
		as          func(context.Context, *codexCarrier) context.Context
		took, waits string
		asked       bool // to run a submission
	}{
		"stopped": {over: "stopped", took: "now A", waits: "B", asked: true},
		"stopped, asked to wait": {over: "stopped", took: "now A", waits: "B", asked: true, as: func(ctx context.Context, c *codexCarrier) context.Context {
			c.queue = true
			return sessionassistant.WithInterject(ctx, false)
		}},
		"stopped, from Persona": {over: "stopped", took: "now", waits: "A B", as: func(ctx context.Context, c *codexCarrier) context.Context {
			c.queue, c.background = true, true
			return ctx
		}},
		"ended": {over: "ended", took: "now A", waits: "B"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startCodexLine("codex", "A")
			if _, err := l.sends(sessionassistant.WithInterject(t.Context(), true), l.carries(), "now"); err != nil {
				t.Fatal(err)
			}
			l.asked = nil
			l.faults["thread/queue/add"] = tc.over
			ctx, c := t.Context(), l.carries()
			if tc.as != nil {
				ctx = tc.as(ctx, &c)
			}
			if how, err := l.sends(ctx, c, "B"); err != nil || how != agentexec.SendQueued {
				t.Fatalf("%v, %v", how, err)
			}
			l.has(t, tc.took, tc.waits)
			if slices.Contains(l.asked, "thread/queue/start") != tc.asked {
				t.Errorf("asked %v", l.asked)
			}
		})
	}
}

// While a fallback model is held, every message is marked as from a recovery. It keeps its place all the same.
func TestCodexStoppedQueueOnAFallbackModel(t *testing.T) {
	l := startCodexLine("codex", "A")
	for _, text := range []string{"B", "C"} {
		c := l.carries()
		c.fromRecovery = true
		if how, err := l.sends(t.Context(), c, text); err != nil || how != agentexec.SendQueued {
			t.Fatalf("%s: %v, %v", text, how, err)
		}
	}
	l.runs()
	l.has(t, "A B C", "")
}

// In a process that has just started, the queue waits for Persona's tools as a turn does. Without them nothing is sent.
func TestCodexStoppedQueueWaitsForTheTools(t *testing.T) {
	l := startCodexLine("codex", "A")
	l.cx.AwaitsTools(false, nil)
	l.faults["mcpServerStatus/list"] = "dropped"
	if _, err := l.sends(t.Context(), l.carries(), "B"); err == nil {
		t.Fatal("sent without the tools")
	}
	l.has(t, "", "A")
	l.asked = nil
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendQueued {
		t.Fatalf("%v, %v", how, err)
	}
	if ready, added := slices.Index(l.asked, "mcpServerStatus/list"), slices.Index(l.asked, "thread/queue/add"); ready < 0 || added < ready {
		t.Errorf("asked %v", l.asked)
	}
	l.has(t, "A", "B")
}

// Supervision that waits is not the owner's: it neither holds a message back nor is what the queue goes on with.
func TestCodexStoppedQueueWithSupervision(t *testing.T) {
	l := startCodexLine("codex", supervisionWords)
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendDelivered {
		t.Fatalf("%v, %v", how, err)
	}
	l.has(t, "B", supervisionWords)

	l = startCodexLine("codex", supervisionWords, "A")
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendQueued {
		t.Fatalf("%v, %v", how, err)
	}
	l.has(t, "A", supervisionWords+" B")
}

// Only Codex has the queue: another app-server is not asked for it.
func TestStoppedQueueOfAnotherAppServer(t *testing.T) {
	l := startCodexLine("trae", "A")
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendDelivered {
		t.Fatalf("%v, %v", how, err)
	}
	if !slices.Equal(l.asked, []string{"turn/start"}) {
		t.Errorf("asked %v", l.asked)
	}
}

// The messages that waited run with what the conversation may do now, not with what it could before the Stop.
func TestCodexStoppedQueueRunsOnTheLatestSettings(t *testing.T) {
	approval := func(mode string) string {
		words, _ := codexTurnPayload(codex.ThreadPermissions{}.ForTurn(mode, ""))
		return words
	}
	high, low := approval(proto.ModeBypass), approval(proto.ModeDefault)
	if high == low || low == "" {
		t.Fatalf("a turn runs with %q and then %q", high, low)
	}
	l := startCodexLine("codex")
	l.mode = proto.ModeBypass
	if _, err := l.sends(t.Context(), l.carries(), "first"); err != nil {
		t.Fatal(err)
	}
	if err := l.cx.queueInput(t.Context(), "thread", "old", textInput("A")); err != nil {
		t.Fatal(err)
	}
	l.stops()
	l.mode = proto.ModeDefault
	if _, err := l.sends(t.Context(), l.carries(), "B"); err != nil {
		t.Fatal(err)
	}
	l.runs()
	l.has(t, "first A B", "")
	var ran []string
	for _, one := range l.thread.Took() {
		ran = append(ran, one.Approval)
	}
	if want := []string{high, low, low}; !slices.Equal(ran, want) {
		t.Errorf("the turns ran with %q, want %q", ran, want)
	}
}

// Whatever goes wrong on the way, no message is lost or runs twice, the sender hears what is known, and nothing runs for a
// message that did not go in.
func TestCodexStoppedQueueWhenCodexFails(t *testing.T) {
	const refused, unknown = "refused", "unknown"
	for name, tc := range map[string]struct {
		method, fault string
		want          string // queued, delivered, refused (nothing went in) or unknown
		took, waits   string // after the send
		end           string // what ran once every turn ended, and the next message "N" was sent
	}{
		"no queue in this Codex": {"thread/queue/list", "refused", "delivered", "B", "A", "B A N"},
		"list not answered":      {"thread/queue/list", "dropped", refused, "", "A", "A N"},
		"settings refused":       {"thread/settings/update", "refused", "delivered", "B", "A", "B A N"},
		"settings not answered":  {"thread/settings/update", "lost", refused, "", "A", "A N"},
		"add refused":            {"thread/queue/add", "refused", refused, "", "A", "A N"},
		"add not answered":       {"thread/queue/add", "lost", unknown, "", "A B", "A B N"},
		"add not received":       {"thread/queue/add", "dropped", unknown, "", "A", "A N"},
		"start refused":          {"thread/queue/start", "refused", "queued", "", "A B", "A B N"},
		"start not answered":     {"thread/queue/start", "lost", "queued", "A", "B", "A B N"},
		"start not received":     {"thread/queue/start", "dropped", "queued", "", "A B", "A B N"},
		"turns over at once":     {"thread/queue/start", "over", "queued", "A B", "", "A B N"},
		"own turn over at once":  {"turn/start", "", "queued", "A", "B", "A B N"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startCodexLine("codex", "A")
			l.mode = proto.ModeDefault
			if tc.fault != "" {
				l.faults[tc.method] = tc.fault
			}
			how, err := l.sends(t.Context(), l.carries(), "B")
			have := map[agentexec.SendOutcome]string{agentexec.SendQueued: "queued", agentexec.SendDelivered: "delivered"}[how]
			if err != nil {
				have = refused
				if sessionexec.MaybeDelivered(err) {
					have = unknown
				}
			}
			if have != tc.want {
				t.Errorf("the sender hears %s (%v), want %s", have, err, tc.want)
			}
			l.has(t, tc.took, tc.waits)
			l.runs()
			if _, err := l.sends(t.Context(), l.carries(), "N"); err != nil {
				t.Fatal(err)
			}
			l.runs()
			l.has(t, tc.end, "")
		})
	}
}

// A message that an earlier Send now gave to Codex is not run from the queue as well.
func TestCodexStoppedQueueAfterADoubtfulSendNow(t *testing.T) {
	first := func(l *codexLine) string { return l.thread.Waiting()[0].ID }

	l := startCodexLine("codex", "A1", "A2")
	l.cx.DoubtSend("thread", first(l), "old-0", true) // nobody knows whether the turn took it
	if _, err := l.sends(t.Context(), l.carries(), "B"); codeOf(err) != "send_now_in_doubt" || sessionexec.MaybeDelivered(err) {
		t.Errorf("refused with %v", err)
	}
	l.has(t, "", "A1 A2")

	l = startCodexLine("codex", "A1", "A2")
	l.cx.DoubtSend("thread", first(l), "old-0", false) // the turn took it, only its removal is open
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendQueued {
		t.Fatalf("%v, %v", how, err)
	}
	l.has(t, "A2", "B")

	l = startCodexLine("codex", "A1")
	l.cx.DoubtSend("thread", first(l), "old-0", false)
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendDelivered {
		t.Fatalf("%v, %v", how, err)
	}
	l.has(t, "B", "")

	l = startCodexLine("codex", "A1")
	l.cx.DoubtSend("thread", first(l), "old-0", false)
	l.faults["thread/queue/delete"] = "dropped"
	if _, err := l.sends(t.Context(), l.carries(), "B"); codeOf(err) != "send_now_in_doubt" {
		t.Errorf("refused with %v", err)
	}
	l.has(t, "", "A1")
}

// Of a message whose edit was cut short only one of the two copies runs.
func TestCodexStoppedQueueAfterAHalfDoneEdit(t *testing.T) {
	l := startCodexLine("codex", "A", "A")
	both := l.thread.Waiting()
	l.cx.queueRecovery.Track(&QueueMove{thread: "thread", original: both[0].ID, client: both[1].Client, copyID: both[1].ID, target: removeOriginal})
	if how, err := l.sends(t.Context(), l.carries(), "B"); err != nil || how != agentexec.SendQueued {
		t.Fatalf("%v, %v", how, err)
	}
	l.has(t, "A", "B")
	l.runs()
	l.has(t, "A B", "")
}

// Over any run of sends, stops, ends, restarts and requests that fail: the owner's messages run in the order they were
// sent, none is lost or runs twice, and after a stop nothing runs until the owner asks for it.
func TestCodexStoppedQueueRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		l := startCodexLine("codex")
		l.mode = proto.ModeDefault
		var order []string          // the owner's messages that keep their place, as they were sent
		fate := map[string]string{} // in, out or unknown, by message
		for step := range rapid.IntRange(1, 25).Draw(rt, "steps") {
			text := fmt.Sprintf("m%d", step)
			before, idle := l.took(), l.thread.Turn() == ""
			mayRun := false
			switch act := rapid.SampledFrom([]string{"send", "send", "wait", "interject", "persona", "stop", "end", "fail", "restart", "send now"}).Draw(rt, "act"); act {
			case "send", "wait", "interject", "persona":
				clear(l.faults)
				kinds := []string{"", "", "refused", "lost", "dropped"}
				if !idle {
					kinds = append(kinds, "stopped")
				}
				fault := rapid.SampledFrom(kinds).Draw(rt, "fault")
				if fault == "stopped" {
					l.faults["thread/queue/add"] = fault
				} else if fault != "" {
					methods := []string{"thread/queue/add", "thread/queue/start"}
					if fault != "refused" {
						methods = append(methods, "thread/queue/list", "thread/settings/update")
					}
					l.faults[rapid.SampledFrom(methods).Draw(rt, "method")] = fault
				}
				ctx, c, waited := context.Background(), l.carries(), l.waits()
				switch act {
				case "wait":
					ctx, c.queue = sessionassistant.WithInterject(ctx, false), true
				case "interject":
					ctx = sessionassistant.WithInterject(ctx, true)
				case "persona":
					ctx, c.background, c.queue = sessionassistant.WithSupervision(ctx), true, true
				}
				_, err := l.sends(ctx, c, text)
				fate[text] = "in"
				if err != nil {
					if fate[text] = "out"; sessionexec.MaybeDelivered(err) {
						fate[text] = "unknown"
					}
				}
				// One joins the turn that runs when its sender chose so, or said nothing while none waited.
				joins := !idle && (act == "interject" || act == "send" && waited == "")
				mayRun = joins || idle && (act != "persona" || waited == "")
				if (act == "send" && !joins) || act == "wait" {
					order = append(order, text)
					mayRun = idle || fault == "stopped"
					if (fault == "" || fault == "stopped") && l.thread.Turn() == "" {
						rt.Fatalf("%s was sent and nothing runs", text)
					}
				}
			case "stop":
				l.stops()
			case "end", "fail":
				if !idle {
					l.ends(map[string]string{"end": "completed", "fail": "failed"}[act])
				}
				mayRun = !idle // the turn's end has the queue go on
			case "restart":
				if idle {
					l.connects()
				}
			case "send now":
				entries, err := ListCodexQueue(context.Background(), QueueCall(l.cx.Call), "thread")
				if err != nil {
					rt.Fatal(err)
				}
				_, _ = l.cx.SendQueuedNow(context.Background(), CodexQueueRevision("thread", entries))
				mayRun = true
			}
			clear(l.faults)
			if after := l.took(); !mayRun && after != before {
				rt.Fatalf("%q ran and nobody asked", strings.TrimPrefix(after, before))
			}
			l.agrees(rt, order, fate)
		}
		l.runs()
		for l.waits() != "" {
			if _, err := l.sends(context.Background(), l.carries(), "last"); err != nil {
				rt.Fatal(err)
			}
			l.runs()
		}
		l.agrees(rt, order, fate)
	})
}

// agrees checks every message's place and number.
func (l *codexLine) agrees(rt *rapid.T, order []string, fate map[string]string) {
	took, waits := strings.Fields(l.took()), strings.Fields(l.waits())
	count := map[string]int{}
	for _, text := range slices.Concat(took, waits) {
		count[text]++
	}
	for text, is := range fate {
		if n := count[text]; n > 1 || is == "in" && n != 1 || is == "out" && n != 0 {
			rt.Fatalf("%s is there %d times and its sender heard %s: took %v, waits %v", text, n, is, took, waits)
		}
	}
	var kept []string
	for _, text := range slices.Concat(took, waits) {
		if slices.Contains(order, text) {
			kept = append(kept, text)
		}
	}
	sent := slices.DeleteFunc(slices.Clone(order), func(text string) bool { return count[text] == 0 })
	if !slices.Equal(kept, sent) {
		rt.Fatalf("sent %v, went %v: took %v, waits %v", sent, kept, took, waits)
	}
	if turn := l.thread.Turn(); l.cx.Turn() != turn || l.busy() != (turn != "") {
		rt.Fatalf("the conversation is on turn %q, busy %v, and Codex on %q", l.cx.Turn(), l.busy(), turn)
	}
}
