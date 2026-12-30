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
	saved, savedPoll, savedBots, savedBook := orcaClient, orcaBridgePoll, orcaBotsPoll, orcaBookPath
	orcaClient = func() *orcart.Client { return &orcart.Client{MetaPath: o.Fake.MetaPath} }
	orcaBridgePoll, orcaBotsPoll, orcaBookPath = 50*time.Millisecond, 100*time.Millisecond, func() string { return o.Fake.MetaPath + ".chats" }
	n, hub := runtimeNode(t)
	n.runtimeHost.orca().setTabsPoll(50 * time.Millisecond)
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
		orcaClient, orcaBridgePoll, orcaBotsPoll, orcaBookPath = saved, savedPoll, savedBots, savedBook
	})
	waitFor(t, "the Home Chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.BotHomeUUID]; return ok })
	return n, hub, o
}

// The bot's own run in its home folder folds under its Home Chat as a side session, and its Home Chat stays a row of its
// own. One a reset has just opened has no turn yet, so only Orca's tabs list it: the run and the earlier Home Chat fold
// under it at once, not after its first turn.
func TestOrcaBotRunsFoldUnderTheHomeChat(t *testing.T) {
	n, _, o := orcaBotsBridge(t, nil)
	waitFor(t, "the run folded", func() bool {
		run := listed(t, n)[orcaisotest.BotRunUUID]
		return run.ParentAgentID() == orcaisotest.BotHomeUUID
	})
	if home := listed(t, n)[orcaisotest.BotHomeUUID]; home.ParentAgentID() != "" {
		t.Fatalf("the Home Chat folds under %q", home.ParentAgentID())
	}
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
	writeTranscript(t, home, orcaCwd, sidA, at, user(orcaPreamble("4f000000-0000-4000-8000-000000000001"), map[string]any{"entrypoint": "orca"}), string(reply))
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

// The bridge publishes the chats it lists, Orca session → Persona session, for the workers they dispatch and for
// agentbot.roster. That names the session of each bot's open Home Chat, none once the bridge has stopped, and counts no
// question the owner has answered, though Orca lists it (#41425). The node says each time that the roster changed.
func TestOrcaBridgePublishesItsChats(t *testing.T) {
	n, hub, o := orcaBotsBridge(t, func(proto.Interaction) proto.Resolution { return proto.Resolution{Text: "Yes"} })
	told := 0
	settles := func(session string) {
		t.Helper()
		before := told
		waitFor(t, "a roster with the Home Chat as "+session, func() bool {
			hub.mu.Lock()
			told = strings.Count(strings.Join(hub.events, "\n"), proto.EventOrcaBotsChanged)
			hub.mu.Unlock()
			var roster proto.OrcaBotRoster
			raw, err := nodeCall(t, n, "agentbot.roster", map[string]any{})
			return err == nil && json.Unmarshal(raw, &roster) == nil && len(roster.Bots) == 1 && string(roster.Bots[0].SessionID) == session && roster.Bots[0].NeedsYou == 0 && told > before
		})
	}
	settles(orcaisotest.BotHomeUUID)
	o.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true })
	settles(orcaisotest.BotNewHomeUUID)
	n.runtimeHost.setOrcaBridge(false)
	settles("")
}

// agentbot.roster says that the bots' chats can be read while the bridge lists Orca's chats. A chat started through the
// node is in the list the hub gets by the time it is answered, with the bot's mark and as a row of its own, never folded
// under the Home Chat as the bot's own run is, not even in the first list that has it.
func TestOrcaBotChatStartedHereIsListedApart(t *testing.T) {
	n, hub, o := orcaBotsBridge(t, nil, func(o *orcaisotest.Bots) { o.Question, o.Status = "", "working" })
	waitFor(t, "the run folded", func() bool {
		run := listed(t, n)[orcaisotest.BotRunUUID]
		return run.ParentAgentID() == orcaisotest.BotHomeUUID
	})
	var roster proto.OrcaBotRoster
	if raw, err := nodeCall(t, n, "agentbot.roster", map[string]any{}); err != nil || json.Unmarshal(raw, &roster) != nil || !roster.Chats {
		t.Fatalf("roster %+v %v", roster, err)
	}
	raw, err := nodeCall(t, n, "agentbot.chat.start", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID, OperationID: "op-1"})
	var opened proto.OrcaBotChatOpened
	if err != nil || json.Unmarshal(raw, &opened) != nil || opened.SessionID == "" {
		t.Fatalf("started %+v %v", opened, err)
	}
	seen := 0
	hub.mu.Lock()
	for _, list := range hub.lists {
		for _, row := range list {
			if row.SessionID != opened.SessionID.String() {
				continue
			}
			seen++
			if b := row.Bot(); row.ParentAgentID() != "" || b == nil || b.ID != orcaisotest.BotID || b.Home {
				t.Errorf("listed under %q with the mark %+v", row.ParentAgentID(), b)
			}
		}
	}
	hub.mu.Unlock()
	if seen == 0 {
		t.Error("answered before the hub had a list with it")
	}
	raw, err = nodeCall(t, n, "agentbot.chats", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID})
	var chats proto.OrcaBotChats
	if err != nil || json.Unmarshal(raw, &chats) != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, c := range chats.Chats {
		switch {
		case c.Home:
			kinds[c.SessionID.String()] = "home"
		case c.Automatic:
			kinds[c.SessionID.String()] = "automatic"
		default:
			kinds[c.SessionID.String()] = "chat"
		}
	}
	if kinds[orcaisotest.BotHomeUUID] != "home" || kinds[orcaisotest.BotRunUUID] != "automatic" || kinds[opened.SessionID.String()] != "chat" {
		t.Errorf("the bot's chats %+v", chats.Chats)
	}
	n.runtimeHost.setOrcaBridge(false)
	if raw, err := nodeCall(t, n, "agentbot.roster", map[string]any{}); err != nil || strings.Contains(string(raw), `"chats"`) {
		t.Errorf("the roster without a bridge: %s %v", raw, err)
	}
	if _, err := nodeCall(t, n, "agentbot.chats", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}); err == nil || o.Started() != 1 {
		t.Errorf("chats without a bridge: %v, %d made", err, o.Started())
	}
}

// A card names a bot only on the word of the built-in bridge: any other runtime could pass for one in the Inbox.
func TestOnlyTheOrcaBridgeNamesACardsBot(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "mine", "title": "mine", "cwd": "/w/app"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["mine"]; return ok })
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Dismiss: true} }
	hub.mu.Unlock()
	var res proto.Resolution
	if err := host.peer.Call(t.Context(), "interaction.create", map[string]any{"interaction": map[string]any{"kind": "question", "session_id": "mine",
		"questions": []map[string]any{{"question": "Which?", "options": []any{}}}, "bot": map[string]any{"id": "bot-1", "name": "Helper", "home": true}}}, &res); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.asked) != 1 || hub.asked[0].Bot != nil {
		t.Fatalf("asked as %+v", hub.asked)
	}
}
