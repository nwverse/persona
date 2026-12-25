package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaBotsBridge is a node with a fake hub whose Orca bridge runs against the fake bots, set up by setup before it
// starts; the hub answers cards with resolve (nil: it never answers while the test runs).
func orcaBotsBridge(t *testing.T, resolve func(proto.Interaction) proto.Resolution, setup ...func(o *orcaisotest.Bots)) (*Node, *runtimeHub, *orcaisotest.Bots) {
	t.Helper()
	o := orcaisotest.NewBots(t)
	for _, fn := range setup {
		o.Set(fn)
	}
	saved, savedPoll, savedTabs, savedBots := orcaClient, orcaBridgePoll, orcaTabsPoll, orcaBotsPoll
	orcaClient = func() *orcart.Client { return &orcart.Client{MetaPath: o.Fake.MetaPath} }
	orcaBridgePoll, orcaTabsPoll, orcaBotsPoll = 50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond
	n, hub := runtimeNode(t)
	release := make(chan struct{})
	if resolve == nil {
		resolve = func(proto.Interaction) proto.Resolution { <-release; return proto.Resolution{Dismiss: true} }
	}
	hub.mu.Lock()
	hub.resolve = resolve
	hub.mu.Unlock()
	n.runtimeHost.setOrcaBridge(true)
	t.Cleanup(func() {
		close(release)
		n.runtimeHost.setOrcaBridge(false)
		orcaClient, orcaBridgePoll, orcaTabsPoll, orcaBotsPoll = saved, savedPoll, savedTabs, savedBots
	})
	waitFor(t, "the Home Chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.BotHomeUUID]; return ok })
	return n, hub, o
}

// The bot's own run in its home folder folds under its Home Chat as a side session, and its Home Chat stays a row of
// its own.
func TestOrcaBotRunsFoldUnderTheHomeChat(t *testing.T) {
	n, _, _ := orcaBotsBridge(t, nil)
	waitFor(t, "the run folded", func() bool {
		run := listed(t, n)[orcaisotest.BotRunUUID]
		return run.ParentAgentID() == orcaisotest.BotHomeUUID
	})
	rows := listed(t, n)
	if home := rows[orcaisotest.BotHomeUUID]; home.ParentAgentID() != "" {
		t.Fatalf("the Home Chat folds under %q", home.ParentAgentID())
	}
}

// A question of an item waiting on the owner is one card on the Home Chat with the bot's decisions and quick replies;
// it leaves the phone when the item no longer waits on that question.
func TestOrcaBotItemQuestionIsOneCardTakenDownWhenAnswered(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, nil)
	waitFor(t, "the item's card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // still one card
	hub.mu.Lock()
	asked := append([]proto.Interaction(nil), hub.asked...)
	hub.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("%d cards for one question", len(asked))
	}
	ix := asked[0]
	if ix.Kind != proto.IxQuestion || ix.SessionID != orcaisotest.BotHomeUUID || !strings.HasPrefix(ix.ID, "orcaitem_") || ix.Format != "markdown" ||
		len(ix.Questions) != 1 || !ix.Questions[0].MultiSelect || ix.Questions[0].Recommend != "Front end" ||
		len(ix.Questions[0].Options) != 2 || ix.Questions[0].Options[0].Description != "items 1, 2 and 4" {
		t.Fatalf("card %+v", ix)
	}
	if q := ix.Questions[0].Question; !strings.HasPrefix(q, "**Find latency wins**\n\n**Conclusion:** room left.") ||
		!strings.HasSuffix(q, orcaisotest.BotQuestion) || strings.Contains(q, "- Not now") {
		t.Fatalf("question text %q", q)
	}
	o.Set(func(o *orcaisotest.Bots) { o.Status, o.Question = "working", "" }) // answered in Orca
	waitFor(t, "the card withdrawn", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.cancels) == 1 && hub.cancels[0] == ix.ID
	})
	if n := o.Fake.Count("bots.items.owner.comment"); n != 0 {
		t.Fatalf("answered %d times", n)
	}
}

// The owner's answer goes to the item in Orca's format, naming the question, with the card's id as the request id;
// it is posted once.
func TestOrcaBotItemAnswerGoesBackToOrca(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end, Not now"}}
	})
	waitFor(t, "the answer in Orca", func() bool { return o.Fake.Count("bots.items.owner.comment") > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // still one answer
	got := o.Fake.Params("bots.items.owner.comment")
	if len(got) != 1 {
		t.Fatalf("answered %d times", len(got))
	}
	hub.mu.Lock()
	id := hub.asked[0].ID
	hub.mu.Unlock()
	if got[0]["item"] != orcaisotest.BotItemUID || got[0]["questionId"] != "e4" || got[0]["text"] != "Front end, Not now" || got[0]["requestId"] != id {
		t.Fatalf("comment %v", got[0])
	}
}

// An answer Orca did not take is never dropped: while the item still waits on the question, it goes on the phone
// again as a card of its own, and the answer to that one lands, under that card's id.
func TestOrcaBotItemAnswerOrcaRefusedIsAskedAgain(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
	}, func(o *orcaisotest.Bots) { o.Refuse = 1 })
	waitFor(t, "the answer to the second card in Orca", func() bool { return o.Fake.Count("bots.items.owner.comment") >= 2 })
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // no third card
	hub.mu.Lock()
	asked := append([]proto.Interaction(nil), hub.asked...)
	hub.mu.Unlock()
	got := o.Fake.Params("bots.items.owner.comment")
	if len(asked) != 2 || len(got) != 2 {
		t.Fatalf("%d cards and %d answers, want 2 and 2", len(asked), len(got))
	}
	if asked[0].ID != "orcaitem_b963875dc1c31250" || asked[1].ID != "orcaitem_77364c09a7fc775a" {
		t.Fatalf("card ids %q, %q", asked[0].ID, asked[1].ID)
	}
	if got[0]["requestId"] != asked[0].ID || got[1]["requestId"] != asked[1].ID || got[1]["text"] != "Front end" {
		t.Fatalf("answers %v", got)
	}
}

// answerFrontEnd answers every card with its first option.
func answerFrontEnd(ix proto.Interaction) proto.Resolution {
	return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
}

// orcaItemCards are the cards the hub was asked so far.
func orcaItemCards(hub *runtimeHub) []proto.Interaction {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return append([]proto.Interaction(nil), hub.asked...)
}

// settledReads waits until the bridge has read the items twice more, so whatever it would do next it has done.
func settledReads(t *testing.T, o *orcaisotest.Bots) {
	t.Helper()
	reads := o.Fake.Count("bots.items.list")
	waitFor(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 })
}

// Orca takes no owner's comment from the local socket (1.4.272 and later): the answer goes into the chat the item was
// raised in as the owner's message, once, and the question is not asked again (#41191). Until then the card was marked
// done and the answer dropped, which this test used to pin (#19487).
func TestOrcaBotItemAnswerGoesIntoTheChatWhenOrcaTakesNoComment(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, answerFrontEnd, func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	waitFor(t, "the answer in the chat", func() bool { return len(o.Took()) > 0 })
	settledReads(t, o)
	if cards, comments := len(orcaItemCards(hub)), o.Fake.Count("bots.items.owner.comment"); cards != 1 || comments != 1 {
		t.Fatalf("%d cards and %d comments, want 1 and 1", cards, comments)
	}
	got := o.Took()
	if len(got) != 1 || got[0].Chat != orcaisotest.BotHome || got[0].Text != "Item 1 “Find latency wins”:\nWhich first? → Front end" {
		t.Fatalf("messages %+v", got)
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// The answer goes to the chat that asked while it is open, not to the Home Chat; once that chat is closed, to the
// bot's open Home Chat.
func TestOrcaBotItemAnswerGoesToTheChatThatAsked(t *testing.T) {
	_, _, o := orcaBotsBridge(t, answerFrontEnd, func(o *orcaisotest.Bots) { o.OwnerOnly, o.Raised = true, orcaisotest.BotNewHome })
	waitFor(t, "the answer in the chat", func() bool { return len(o.Took()) > 0 })
	if got := o.Took(); got[0].Chat != orcaisotest.BotNewHome {
		t.Fatalf("sent to %q, want the chat that asked", got[0].Chat)
	}
}

func TestOrcaBotItemAnswerFollowsTheHomeChat(t *testing.T) {
	answer := make(chan struct{})
	n, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution { <-answer; return answerFrontEnd(ix) },
		func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	waitFor(t, "the card", func() bool { return len(orcaItemCards(hub)) == 1 })
	o.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true }) // a reset while the card is up
	waitFor(t, "the first Home Chat listed closed", func() bool {
		s, ok := listed(t, n)[orcaisotest.BotHomeUUID]
		return ok && s.Status == proto.StatusOffline
	})
	close(answer)
	waitFor(t, "the answer in a chat", func() bool { return len(o.Took()) > 0 })
	if got := o.Took(); got[0].Chat != orcaisotest.BotNewHome {
		t.Fatalf("sent to %q, want the open Home Chat", got[0].Chat)
	}
}

// Orca said once that it takes no comment from here: the next answers go straight to the chat, until Orca was started
// again.
func TestOrcaBotItemCommentIsTriedOncePerRuntime(t *testing.T) {
	_, _, o := orcaBotsBridge(t, answerFrontEnd, func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	waitFor(t, "the first answer", func() bool { return len(o.Took()) == 1 })
	o.Set(func(o *orcaisotest.Bots) { o.Question = "e5" }) // the bot asks something else
	waitFor(t, "the second answer", func() bool { return len(o.Took()) == 2 })
	if n := o.Fake.Count("bots.items.owner.comment"); n != 1 {
		t.Fatalf("%d comments tried on one runtime, want 1", n)
	}
	if err := o.Fake.Restart("test-token-2"); err != nil {
		t.Fatal(err)
	}
	o.Set(func(o *orcaisotest.Bots) { o.Question, o.OwnerOnly = "e6", false }) // this one takes comments
	waitFor(t, "the comment tried again", func() bool { return o.Fake.Count("bots.items.owner.comment") == 2 })
	settledReads(t, o)
	if n := len(o.Took()); n != 2 {
		t.Fatalf("%d messages, want 2: the last answer was a comment", n)
	}
}

// The bridge starts again before the bot dealt with the answer, and the hub hands it the same answer: Orca replays the
// operation, and the chat gets the message once.
func TestOrcaBotItemAnswerIsSentOnceAcrossARestart(t *testing.T) {
	n, hub, o := orcaBotsBridge(t, answerFrontEnd, func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	waitFor(t, "the answer in the chat", func() bool { return len(o.Took()) > 0 })
	n.runtimeHost.setOrcaBridge(false)
	n.runtimeHost.setOrcaBridge(true)
	waitFor(t, "the card asked again", func() bool { return len(orcaItemCards(hub)) == 2 })
	settledReads(t, o)
	if cards := orcaItemCards(hub); cards[0].ID != cards[1].ID {
		t.Fatalf("card ids %q, %q", cards[0].ID, cards[1].ID)
	}
	if got := o.Took(); len(got) != 1 {
		t.Fatalf("messages %+v, want one", got)
	}
}

// Orca took the message but its answer got lost: it is sent again under the same operation, never asked again, and the
// chat has it once.
func TestOrcaBotItemAnswerWithALostReplyIsNotSentTwice(t *testing.T) {
	_, hub, o := orcaBotsBridge(t, answerFrontEnd, func(o *orcaisotest.Bots) { o.OwnerOnly, o.LostSends = true, 1 })
	waitFor(t, "the answer in the chat", func() bool { return len(o.Took()) > 0 })
	settledReads(t, o)
	settledReads(t, o)
	if cards, got := orcaItemCards(hub), o.Took(); len(cards) != 1 || len(got) != 1 {
		t.Fatalf("%d cards and messages %+v, want one of each", len(cards), got)
	}
}

// An answer that cannot be delivered is never dropped: the question comes back as a card of its own that says why, and
// the answer to that one is delivered.
func TestOrcaBotItemAnswerNotDeliveredComesBackSayingWhy(t *testing.T) {
	const unknown = "agent_session_operation_unknown"
	for _, tc := range []struct {
		name string
		// meanwhile happens while the first card is up, mended while the second one is.
		meanwhile, mended func(o *orcaisotest.Bots)
		why               string
	}{
		{"refused", func(o *orcaisotest.Bots) { o.SendCodes = []string{"agent_session_conflict"} }, nil,
			"Orca turned it down: Orca's words for agent_session_conflict"},
		{"outcome unknown", func(o *orcaisotest.Bots) { o.SendCodes = []string{unknown, unknown, unknown} }, nil,
			"It’s not clear whether the bot got your last answer."},
		{"no open chat", func(o *orcaisotest.Bots) { o.Closed, o.NoHome = true, true },
			func(o *orcaisotest.Bots) { o.Home, o.NoHome = orcaisotest.BotNewHome, false }, "couldn’t find an open chat of the bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := make(chan struct{}), make(chan struct{})
			n, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
				if strings.Contains(ix.Questions[0].Question, "last answer") {
					<-second
				} else {
					<-first
				}
				return answerFrontEnd(ix)
			}, func(o *orcaisotest.Bots) { o.OwnerOnly = true })
			waitFor(t, "the card", func() bool { return len(orcaItemCards(hub)) == 1 })
			o.Set(tc.meanwhile)
			if tc.mended != nil {
				waitFor(t, "the chat listed closed", func() bool {
					s, ok := listed(t, n)[orcaisotest.BotHomeUUID]
					return ok && s.Status == proto.StatusOffline
				})
			}
			close(first)
			waitFor(t, "the card back", func() bool { return len(orcaItemCards(hub)) == 2 })
			cards := orcaItemCards(hub)
			if q := cards[1].Questions[0].Question; !strings.Contains(q, tc.why) || !strings.Contains(q, "**Find latency wins**") || cards[1].ID == cards[0].ID {
				t.Fatalf("the card back (%s, after %s) asks %q, want why: %q", cards[1].ID, cards[0].ID, q, tc.why)
			}
			if got := o.Took(); len(got) != 0 {
				t.Fatalf("messages %+v before the second answer", got)
			}
			if tc.mended != nil {
				o.Set(tc.mended)
			}
			close(second)
			waitFor(t, "the second answer in the chat", func() bool { return len(o.Took()) == 1 })
			settledReads(t, o)
			if n := len(orcaItemCards(hub)); n != 2 {
				t.Fatalf("%d cards, want 2", n)
			}
		})
	}
}

// Orca stops as the owner answers: once it runs again and the item still waits, the question is back as a new card (the
// hub refuses an id used before), and the answer to that one is delivered.
func TestOrcaBotItemAnswerWhileOrcaIsStoppedComesBack(t *testing.T) {
	var fake *orcaisotest.Bots
	stopped := make(chan struct{})
	n, hub, o := orcaBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		select {
		case <-stopped:
		default:
			fake.Fake.Stop()
			close(stopped)
		}
		return answerFrontEnd(ix)
	}, func(o *orcaisotest.Bots) { fake, o.OwnerOnly = o, true })
	<-stopped
	waitFor(t, "Orca's chats listed closed", func() bool {
		s, ok := listed(t, n)[orcaisotest.BotHomeUUID]
		return ok && s.Status == proto.StatusOffline
	})
	if err := o.Fake.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the answer in the chat", func() bool { return len(o.Took()) == 1 })
	if cards := orcaItemCards(hub); len(cards) != 2 || cards[1].ID == cards[0].ID {
		t.Fatalf("cards %+v, want a second one under its own id", cards)
	}
}

// After a reset Orca closed the bot's first Home Chat, which the bridge now lists Closed: an item raised there is
// asked on the bot's open Home Chat, where the owner talks to the bot.
func TestOrcaBotItemRaisedInAClosedChatIsAskedOnTheHomeChat(t *testing.T) {
	n, hub, o := orcaBotsBridge(t, nil, func(o *orcaisotest.Bots) { o.Question = "" })
	o.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true })
	waitFor(t, "the first Home Chat listed closed", func() bool {
		s, ok := listed(t, n)[orcaisotest.BotHomeUUID]
		return ok && s.Status == proto.StatusOffline
	})
	o.Set(func(o *orcaisotest.Bots) { o.Question = "e4" }) // the item, raised in the first Home Chat, asks now
	waitFor(t, "the item's card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) > 0 })
	hub.mu.Lock()
	ix := hub.asked[0]
	hub.mu.Unlock()
	if ix.SessionID != orcaisotest.BotNewHomeUUID {
		t.Fatalf("asked on %q, want the open Home Chat %q", ix.SessionID, orcaisotest.BotNewHomeUUID)
	}
}

// A Home Chat a reset has just opened has no turn yet, so only Orca's tabs list it: the bot's own run and its earlier
// Home Chat fold under it at once, not after its first turn.
func TestOrcaBotRunsFoldUnderAHomeChatOnlyTheTabsList(t *testing.T) {
	n, _, o := orcaBotsBridge(t, nil)
	waitFor(t, "the run folded", func() bool {
		run := listed(t, n)[orcaisotest.BotRunUUID]
		return run.ParentAgentID() == orcaisotest.BotHomeUUID
	})
	o.Set(func(o *orcaisotest.Bots) {
		o.Home = orcaisotest.BotTabHome
		o.Tabs = []any{map[string]any{"type": "agent-session", "sessionId": orcaisotest.BotTabHome, "agent": "claude", "title": "Helper"}}
	})
	waitFor(t, "the run folded under the new Home Chat", func() bool {
		rows := listed(t, n)
		run, first := rows[orcaisotest.BotRunUUID], rows[orcaisotest.BotHomeUUID]
		return run.ParentAgentID() == orcaisotest.BotTabHomeUUID && first.ParentAgentID() == orcaisotest.BotTabHomeUUID
	})
	if home := listed(t, n)[orcaisotest.BotTabHomeUUID]; home.ParentAgentID() != "" {
		t.Fatalf("the new Home Chat folds under %q", home.ParentAgentID())
	}
}

// orcaPreamble is the first prompt Orca's orchestration gives a worker, naming coordinator's Orca session.
func orcaPreamble(coordinator string) string {
	return "You are working inside Orca, a multi-agent IDE. You are a dispatched worker." + "\nYour coordinator's Orca session ID is: orca_session_id:" + coordinator +
		"\nYour task ID is: task_000000000001\nYour Orca session ID is: orca_session_id:00000000-0000-4000-8000-0000000000ff\n\nPolish the draft."
}

// A Claude transcript that opens with Orca's dispatch preamble is a worker's after its terminal closed too: listed
// stopped, it is an orphan subagent. A fork the user branched off a worker (its records name forkedFrom) is the user's
// own conversation, and an ordinary session is left alone.
func TestOrcaWorkerTranscriptListsAsSubagent(t *testing.T) {
	n, _, _, _, home := orcaNode(t)
	user := func(text string, extra map[string]any) string {
		line := map[string]any{"type": "user", "cwd": orcaCwd, "message": map[string]any{"role": "user", "content": text}}
		for k, v := range extra {
			line[k] = v
		}
		b, _ := json.Marshal(line)
		return string(b)
	}
	// A reply long enough for the stopped list, which leaves out transcripts that say next to nothing.
	reply, _ := json.Marshal(map[string]any{"type": "assistant", "cwd": orcaCwd,
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": strings.Repeat("Polished. ", 300)}}}})
	at := time.Now().Add(-time.Hour)
	writeTranscript(t, home, orcaCwd, sidA, at, user(orcaPreamble("4f000000-0000-4000-8000-000000000001"), nil), string(reply))
	writeTranscript(t, home, orcaCwd, sidB, at, user(orcaPreamble("4f000000-0000-4000-8000-000000000001"),
		map[string]any{"forkedFrom": map[string]any{"sessionId": sidA}}), string(reply))
	writeTranscript(t, home, orcaCwd, sidC, at, user("Polish the draft.", nil), string(reply))
	m := byID(listSessions(t, n))
	for id, worker := range map[string]bool{sidA: true, sidB: false, sidC: false} {
		s, ok := m[id]
		if !ok {
			t.Fatalf("%s not listed", id)
		}
		if s.IsSubagent != worker || s.ParentSessionID != "" || s.AgentIntroduced() != worker {
			t.Errorf("%s: is_subagent %v, parent %q, agent_introduced %v; want worker %v", id, s.IsSubagent, s.ParentSessionID, s.AgentIntroduced(), worker)
		}
	}
}

// The bridge publishes the Orca chats it lists, Orca session id → Persona session id, for the workers they dispatch,
// and takes them back when it stops.
func TestOrcaBridgePublishesItsChats(t *testing.T) {
	n, _, _ := orcaBotsBridge(t, nil)
	waitFor(t, "the chats published", func() bool { return n.orcaChatSessions()[orcaisotest.BotHome] == orcaisotest.BotHomeUUID })
	n.runtimeHost.setOrcaBridge(false)
	waitFor(t, "the chats taken back", func() bool { return n.orcaChatSessions() == nil })
}
