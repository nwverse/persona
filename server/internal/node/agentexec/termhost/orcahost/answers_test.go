package orcahost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// waitingSince is when Orca wrote the request below down.
	waitingSince = 1793850000000
	// aBashRequest is a chat's request to run a command.
	aBashRequest = `[{"itemId":"it-1","revision":2,"observedAt":1793850000000,"body":{"kind":"approval","title":"Allow Bash?",
"detail":"{\"command\":\"rm -rf build\"}","options":[{"id":"allow","label":"Allow"},{"id":"deny","label":"Deny"}],"resolution":{"state":"pending"}}}]`
	// twoQuestions is one request that asks two things.
	twoQuestions = `[{"itemId":"q-1","revision":1,"observedAt":1793850000000,"body":{"kind":"question","options":[],"questions":[
{"id":"a","question":"Which tests?","multiSelect":true,"options":[{"id":"u","label":"Unit"},{"id":"e","label":"E2E","description":"the slow ones"}]},
{"id":"b","question":"Where?","multiSelect":false,"options":[{"id":"s","label":"staging"}]}],"resolution":{"state":"pending"}}}]`
)

// chatsLocal lists the fake's chats as they are.
type chatsLocal struct{ startLocal }

func (chatsLocal) NoteChat(orca, _, _, title string, _ Worktree, updated int64, _ time.Time) (string, string, int64) {
	return "persona-of-" + orca, title, updated
}

func (chatsLocal) AppendClosed(rows []*orcawire.SessionRow, _ map[string]bool, _ map[string]string, _ map[string]bool, _ time.Time) []*orcawire.SessionRow {
	return rows
}

func (chatsLocal) Flush()                                         {}
func (chatsLocal) PublishChats(map[string]string)                 {}
func (chatsLocal) PublishBotHomes(*BotHomes)                      {}
func (chatsLocal) Preview(text string) string                     { return text }
func (chatsLocal) LauncherModelLimit() int                        { return 200 }
func (chatsLocal) ToolSummary(_ string, _ json.RawMessage) string { return "rm -rf build" }

// cardHub is the other end of a bridge on the fake chats: it takes the bridge's rows and cards, and ends a card when it
// is told to.
type cardHub struct {
	t     *testing.T
	o     *orcaisotest.Chats
	mu    sync.Mutex
	rows  []*orcawire.SessionRow
	cards []proto.Interaction
	ends  []chan cardEnd // by card
	gone  []string       // the ids the bridge took back
}

// cardEnd is how a card ends: what was answered, or an error of the call.
type cardEnd struct {
	res proto.Resolution
	err error
}

// runCards runs a bridge on o until the test ends.
func runCards(t *testing.T, o *orcaisotest.Chats) *cardHub {
	t.Helper()
	h := &cardHub{t: t, o: o}
	ctx, cancel := context.WithCancel(context.Background())
	hubEnd, bridgeEnd := net.Pipe()
	peer := rpc.New("h", hubEnd)
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "interaction.create" {
			return map[string]any{}, nil
		}
		var p interactionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		end := make(chan cardEnd, 1)
		h.mu.Lock()
		h.cards, h.ends = append(h.cards, *p.Interaction), append(h.ends, end)
		h.mu.Unlock()
		select {
		case e := <-end:
			return e.res, e.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	peer.OnEvent = func(event string, params json.RawMessage) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch event {
		case "runtime.sessions":
			var p sessionsPush
			if json.Unmarshal(params, &p) == nil {
				h.rows = p.Sessions
			}
		case "interaction.cancel":
			var p interactionCancelParams
			if json.Unmarshal(params, &p) == nil {
				h.gone = append(h.gone, p.ID)
			}
		}
	}
	ended := make(chan struct{})
	go func() { _ = peer.Serve(ctx, hubEnd) }()
	go func() {
		defer close(ended)
		b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, bridgeEnd, chatsLocal{}, t.Logf)
		_ = b.Run(ctx, "test", "instance", 15*time.Millisecond, 15*time.Millisecond, time.Hour)
	}()
	t.Cleanup(func() { cancel(); _ = hubEnd.Close(); <-ended })
	return h
}

func (h *cardHub) eventually(what string, ok func() bool) {
	h.t.Helper()
	tick, late := time.NewTicker(3*time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-late:
			h.t.Fatalf("timed out waiting for %s: %d cards", what, len(h.asked()))
		}
	}
}

func (h *cardHub) asked() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.cards)
}

// card waits for the n-th card (from 1) and that no other comes with the next refreshes.
func (h *cardHub) card(n int) proto.Interaction {
	h.t.Helper()
	h.eventually(fmt.Sprintf("card %d", n), func() bool { return len(h.asked()) >= n })
	reads := h.o.Fake.Count("worktree.ps")
	h.eventually("three more refreshes", func() bool { return h.o.Fake.Count("worktree.ps") >= reads+3 })
	cards := h.asked()
	if len(cards) != n {
		h.t.Fatalf("%d cards, want %d", len(cards), n)
	}
	return cards[n-1]
}

// end ends the n-th card (from 1).
func (h *cardHub) end(n int, res proto.Resolution, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ends[n-1] <- cardEnd{res, err}
}

func (h *cardHub) row(orca string) *orcawire.SessionRow {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rows {
		if string(r.SessionID) == "persona-of-"+orca {
			return r
		}
	}
	return nil
}

func (h *cardHub) takenBack(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.gone, id)
}

// answers are the answers Orca was sent, without the bridge's question who may answer.
func (h *cardHub) answers() int {
	return len(h.o.Answered("agentSession.respondToApproval")) + len(h.o.Answered("agentSession.respondToQuestion"))
}

// onlyInOrca is a fake Orca that takes answers and permission modes only in its own apps.
func onlyInOrca(t *testing.T) *orcaisotest.Chats {
	o := orcaisotest.NewChats(t)
	o.With(func(o *orcaisotest.Chats) { o.PersonOnly = true })
	return o
}

// A request of an Orca that takes answers only in its own apps is one card to read from the start, with the time Orca
// has for it; Orca is asked once who may answer. The card goes when the request was answered in Orca.
func TestOrcaRequestOnlyOrcaAnswersIsACardToRead(t *testing.T) {
	o := onlyInOrca(t)
	o.Set("blocked", aBashRequest)
	h := runCards(t, o)
	ix := h.card(1)
	if !ix.TerminalOnly || ix.AnswerIn != proto.AnswerAppOrca || !ix.AnsweredElsewhere() || ix.Kind != proto.IxPermission ||
		ix.ToolName != "Bash" || ix.Summary != "rm -rf build" || !ix.CreatedAt.Equal(time.UnixMilli(waitingSince)) {
		t.Fatalf("card %+v", ix)
	}
	if asked := o.Fake.Count("agentSession.respondToApproval"); asked != 1 || h.answers() != 0 {
		t.Fatalf("asked who may answer %d times and answered %d times, want once and never", asked, h.answers())
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
	o.Set("working", "[]")
	h.eventually("the card taken back", func() bool { return h.takenBack(ix.ID) })
}

// Several questions are one text, each with its choices under it: the apps page through no card they lock.
func TestOrcaQuestionsToReadAreOneText(t *testing.T) {
	o := onlyInOrca(t)
	o.Set("blocked", twoQuestions)
	ix := runCards(t, o).card(1)
	if want := "1. Which tests?\n• Unit\n• E2E — the slow ones\n\n2. Where?\n• staging"; len(ix.Questions) != 1 || ix.Questions[0].Question != want ||
		len(ix.Questions[0].Options) != 0 {
		t.Fatalf("questions %+v, want one: %q", ix.Questions, want)
	}
}

// An Orca that takes answers gets them, from a card as it always was.
func TestOrcaRequestIsAnsweredWhereOrcaTakesIt(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.Set("blocked", twoQuestions)
	h := runCards(t, o)
	ix := h.card(1)
	if ix.TerminalOnly || ix.AnswerIn != "" || len(ix.Questions) != 2 {
		t.Fatalf("card %+v", ix)
	}
	h.end(1, proto.Resolution{Answers: map[string]string{"Which tests?": "Unit", "Where?": "staging"}}, nil)
	h.eventually("the answer in Orca", func() bool { return h.answers() == 1 })
}

// Who may answer is also learned from an answer Orca turns down (it did not say when asked): the request comes back
// once, as a card to read, and no answer is sent again. An Orca started again is asked again.
func TestOrcaRefusedAnswerTeachesTheBridge(t *testing.T) {
	o := orcaisotest.NewChats(t)
	h := runCards(t, o)
	h.eventually("Orca asked who may answer", func() bool { return o.Fake.Count("agentSession.respondToApproval") == 1 })
	o.With(func(o *orcaisotest.Chats) { o.PersonOnly = true })
	o.Set("blocked", aBashRequest)
	first := h.card(1)
	if first.TerminalOnly {
		t.Fatal("a card to read before Orca turned an answer down")
	}
	h.end(1, proto.Resolution{Allow: proto.Bool(true)}, nil)
	second := h.card(2)
	if !second.AnsweredElsewhere() || second.ID == first.ID || second.Reason != "" || h.answers() != 1 {
		t.Fatalf("card %+v after %d answers, want one to read after one", second, h.answers())
	}
	o.With(func(o *orcaisotest.Chats) { o.PersonOnly = false })
	if err := o.Fake.Restart("another-token"); err != nil {
		t.Fatal(err)
	}
	third := h.card(3)
	if third.TerminalOnly || third.ID == second.ID {
		t.Fatalf("card %+v on an Orca that takes answers", third)
	}
}

// The hub went away under a card to read: it is asked again under its id and its time, so the hub goes on with it.
func TestOrcaCardToReadSurvivesTheHub(t *testing.T) {
	saved := orcaAskRetry
	orcaAskRetry = 10 * time.Millisecond
	t.Cleanup(func() { orcaAskRetry = saved })
	o := onlyInOrca(t)
	o.Set("blocked", aBashRequest)
	h := runCards(t, o)
	first := h.card(1)
	h.end(1, proto.Resolution{}, errors.New("node going away"))
	if again := h.card(2); again.ID != first.ID || !again.CreatedAt.Equal(first.CreatedAt) || h.takenBack(first.ID) {
		t.Fatalf("asked again as %s at %s, want %s at %s", again.ID, again.CreatedAt, first.ID, first.CreatedAt)
	}
	// Ended by the hub although nobody can hand it back (an id it has ended before): put up again under the next id.
	h.end(2, proto.Resolution{Dismiss: true}, nil)
	if next := h.card(3); next.ID == first.ID || !h.takenBack(first.ID) {
		t.Fatalf("the next card is %s, want another than %s, which goes", next.ID, first.ID)
	}
}

// A card to read is put up again when its time ran out, and left alone when it keeps ending at once.
func TestOrcaCardToReadComesBackWhileItIsWanted(t *testing.T) {
	a := &orcaAsk{}
	for i := 1; i < orcaReadTries; i++ {
		if a.readAgain(time.Second); a.attempt != i || a.retryAt.IsZero() {
			t.Fatalf("ended at once %d times: %+v", i, a)
		}
		a.retryAt = time.Time{}
	}
	if a.readAgain(time.Second); a.attempt != orcaReadTries-1 || !a.retryAt.IsZero() {
		t.Fatalf("still put up after %d times: %+v", orcaReadTries, a)
	}
	if a.readAgain(24 * time.Hour); a.attempt != orcaReadTries || a.retryAt.After(time.Now()) || a.atOnce != 0 {
		t.Fatalf("its time ran out: %+v", a)
	}
}

// Where Orca changes permission modes only in its own apps, a chat lists the one it runs in and plan; another one is
// refused before anything changes, plan is still switched, and leaving it does not touch the permission mode.
func TestOrcaModesOnlyOrcaChanges(t *testing.T) {
	o := onlyInOrca(t)
	h := runCards(t, o)
	h.eventually("the Claude chat's modes", func() bool {
		r := h.row(orcaisotest.ChatID)
		return r != nil && r.Capabilities != nil && slices.Equal(r.Capabilities.PermissionModes, []string{"acceptEdits", "plan"})
	})
	b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, chatsLocal{}, t.Logf)
	head := func(o *orcart.Options) { b.heads[orcaisotest.ChatID] = &orcaHead{opts: o} }
	set := func(mode, effort string) error {
		return b.setModes(t.Context(), orcaisotest.ChatID, "claude", mode, effort, "")
	}
	sent := func() string {
		var out []string
		for _, p := range o.Fake.Params("agentSession.setOption") {
			out = append(out, fmt.Sprint(p["key"], " ", p["value"]))
		}
		o.Fake.Reset()
		return strings.Join(out, ", ")
	}
	head(&orcart.Options{PermissionMode: "accept-edits"})
	var re *rpc.Error
	if err := set("bypassPermissions", "high"); !errors.As(err, &re) || re.Code != "unsupported" || !strings.Contains(string(re.Data), "orca_mode_in_orca") {
		t.Fatalf("full access: %v", err)
	}
	if got := sent(); got != "" {
		t.Fatalf("changed %s before refusing", got)
	}
	if err := set("plan", "high"); err != nil || sent() != "effort high, interactionMode plan" {
		t.Fatalf("plan: %v", err)
	}
	head(&orcart.Options{PermissionMode: "accept-edits", InteractionMode: "plan"})
	if err := set("acceptEdits", ""); err != nil || sent() != "interactionMode default" {
		t.Fatalf("leaving plan: %v", err)
	}
}
