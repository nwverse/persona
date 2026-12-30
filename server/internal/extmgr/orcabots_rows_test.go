package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
)

// twoBots is machine-b's roster: "Helper" rests with a question waiting, "Nightly" works.
func twoBots() proto.OrcaBotRoster {
	return proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{
		{BotID: "bot-1", Name: "Helper", Agent: "claude", HomeSessionID: "chat-home", SessionID: "persona-1", LastActiveMs: 1000,
			Folder: "/home/example/.orca/bots/helper", NeedsYou: 1, Open: 2, State: proto.OrcaBotStateIdle, LastSaid: "The fix is ready.", Ask: "Merge it?"},
		{BotID: "bot-2", Name: "Nightly", Agent: "codex", HomeSessionID: "chat-nightly", SessionID: "persona-2", LastActiveMs: 2000,
			Folder: "/home/example/.orca/bots/nightly", State: proto.OrcaBotStateWorking, LastSaid: "Looking."}}}
}

func botSource(bot, name string) string {
	return "bot_" + agents.DiscoveredBot("machine-b", bot, name).ID
}

// botRows are the bots' rows as the apps get them, by title, over GET /api/v1/agents/sessions.
func botRows(t *testing.T, hd http.Handler, path string) map[string]map[string]any {
	t.Helper()
	code, out := do(t, hd, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("%s: %d %v", path, code, out)
	}
	list, ok := out["sessions"].([]any)
	if !ok {
		list, _ = out["items"].([]any)
	}
	rows := map[string]map[string]any{}
	for _, x := range list {
		row, _ := x.(map[string]any)
		if summary, ok := row["summary"].(map[string]any); ok { // a paged list's entry
			row = summary
		}
		rows[row["title"].(string)] = row
	}
	return rows
}

// toldOf are the ids of the "agents" events the apps got since the last call.
func toldOf(h *Manager, seen *int) []string {
	events := hubOf(h).broadcastsOf("agents")
	var ids []string
	for _, e := range events[*seen:] {
		for _, id := range e["session_ids"].([]any) {
			ids = append(ids, id.(string))
		}
	}
	*seen = len(events)
	return ids
}

// The list, a session and the paged list carry each bot as its computer's roster last had it, and ask no computer: with
// two bots a list used to cost a call for each.
func TestOrcaBotRowsComeFromTheRoster(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	peer.set(func(p *orcaBotsPeer) { p.roster = twoBots() })
	h.initAgents()
	mux := http.NewServeMux()
	h.agentRoutes(mux)
	h.discoverOrcaBots(t.Context())
	peer.set(func(p *orcaBotsPeer) { p.calls = nil })

	for _, path := range []string{"/api/v1/agents/sessions", "/api/v1/agents/sessions?limit=20"} {
		rows := botRows(t, mux, path)
		helper, nightly := rows["Helper"], rows["Nightly"]
		if len(rows) != 2 || helper == nil || nightly == nil {
			t.Fatalf("%s: %v", path, rows)
		}
		want := map[string]any{"botId": "bot-1", "machineId": "machine-b", "machineName": "Machine B", "sessionId": "persona-1", "agent": "claude",
			"status": "needs_you", "needsYou": 1.0, "openItems": 2.0, "ask": "Merge it?"}
		got, _ := helper["bot"].(map[string]any)
		if a, b := string(mustJSON(got)), string(mustJSON(want)); a != b || helper["previewText"] != "The fix is ready." || helper["canSend"] != true {
			t.Errorf("%s: bot %s, want %s (row %v)", path, a, b, helper)
		}
		if bot, _ := nightly["bot"].(map[string]any); bot["status"] != "working" || bot["ask"] != nil {
			t.Errorf("%s: the bot at work %v", path, nightly)
		}
	}
	code, out := do(t, mux, "GET", "/api/v1/agents/sessions/"+botSource("bot-1", "Helper")+":endpoint", "")
	if s, _ := out["session"].(map[string]any); code != 200 || s["bot"] == nil {
		t.Errorf("one session: %d %v", code, out)
	}
	if code, out = do(t, mux, "GET", "/api/v1/agents", ""); code != 200 || len(out["sources"].([]any)) != 2 {
		t.Errorf("sources: %d %v", code, out)
	}
	if len(peer.calls) != 0 {
		t.Errorf("a list asked the computer: %v", peer.calls)
	}

	// The assistant's list still names each Home Chat, though this roster has no titles of chats: after its bot.
	res, handled := h.CallTool(t.Context(), "machine-a", "conv-1", orcaBotListTool, json.RawMessage(`{}`), true)
	var told struct{ Bots []orcaBotRow }
	if !handled || res.IsError || json.Unmarshal([]byte(res.Content[0].Text), &told) != nil || len(told.Bots) != 2 ||
		told.Bots[0].HomeChat != "Helper" || told.Bots[1].HomeChat != "Nightly" || told.Bots[0].NeedsYou != 1 || told.Bots[0].Open != 2 {
		t.Errorf("the assistant's list: %+v %+v", res, told)
	}
}

// The apps are told of the bots whose rows changed and of no other, once, and of none after a read with nothing new.
func TestOrcaBotsTellOnlyWhatChanged(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	peer.set(func(p *orcaBotsPeer) { p.roster = twoBots() })
	h.initAgents()
	h.discoverOrcaBots(t.Context())
	seen := 0
	toldOf(h, &seen)
	h.discoverOrcaBots(t.Context())
	h.agents.PollOnce(t.Context())
	h.agents.PollOnce(t.Context())
	if ids := toldOf(h, &seen); len(ids) != 0 {
		t.Fatalf("nothing changed, told of %v", ids)
	}
	peer.set(func(p *orcaBotsPeer) {
		b := &p.roster.Bots[1]
		b.State, b.LastSaid, b.LastActiveMs = proto.OrcaBotStateIdle, "Nothing broke.", 3000
	})
	h.discoverOrcaBots(t.Context())
	h.agents.PollOnce(t.Context())
	if ids := toldOf(h, &seen); !slices.Equal(ids, []string{botSource("bot-2", "Nightly") + ":endpoint"}) {
		t.Fatalf("told of %v, want the bot that came to rest", ids)
	}
	list, err := h.agents.Sessions(t.Context(), botSource("bot-2", "Nightly"), "")
	if err != nil || len(list) != 1 || list[0].Bot.Status != proto.BotIdle || list[0].PreviewText != "Nothing broke." || list[0].RankTimeMs != 3000 {
		t.Fatalf("after its turn: %+v %v", list, err)
	}

	// What no row shows is no news: Markdown marks, the title of a chat, another order of the bots. A computer's new name
	// is: it stands in the row of each of its bots.
	peer.set(func(p *orcaBotsPeer) {
		b := &p.roster.Bots[0]
		b.LastSaid, b.HomeTitle = "The **fix** is ready.", "Another title"
		slices.Reverse(p.roster.Bots)
	})
	h.discoverOrcaBots(t.Context())
	if ids := toldOf(h, &seen); len(ids) != 0 {
		t.Fatalf("no row says anything else, told of %v", ids)
	}
	h.machineByID("machine-b").listed.Store(&MachineConfig{ID: "machine-b", Name: "Studio"})
	h.discoverOrcaBots(t.Context())
	both := []string{botSource("bot-1", "Helper") + ":endpoint", botSource("bot-2", "Nightly") + ":endpoint"}
	slices.Sort(both)
	if ids := toldOf(h, &seen); !slices.Equal(ids, both) {
		t.Fatalf("the computer has another name: told of %v, want %v", ids, both)
	}
}

// A computer that goes offline keeps its bots, which say they cannot be reached, and are read again as soon as it is
// back. The apps are told of each both times, and of nothing when it was back before anybody could see it gone.
func TestOrcaBotsOfAComputerThatGoesOffline(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	peer.set(func(p *orcaBotsPeer) { p.roster = twoBots() })
	h.initAgents()
	h.discoverOrcaBots(t.Context())
	seen := 0
	toldOf(h, &seen)
	m := h.machineByID("machine-b")
	online := func(on bool) { m.mu.Lock(); m.online = on; m.mu.Unlock() }
	both := []string{botSource("bot-1", "Helper") + ":endpoint", botSource("bot-2", "Nightly") + ":endpoint"}
	slices.Sort(both)
	statuses := func() map[string]proto.BotStatus {
		list, err := h.agents.Sessions(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]proto.BotStatus{}
		for _, s := range list {
			out[s.Title] = s.Bot.Status
		}
		return out
	}

	online(false)
	if got := statuses(); got["Helper"] != proto.BotNeedsYou || got["Nightly"] != proto.BotWorking {
		t.Fatalf("a row changed before the apps were told: %v", got)
	}
	read := func() { // the read a connect starts, to its end
		t.Helper()
		peer.set(func(p *orcaBotsPeer) { p.calls = nil })
		h.orcaBotsChanged("machine-b")
		eventually(t, 5*time.Second, "the bots read again", func() bool {
			asked := false
			peer.set(func(p *orcaBotsPeer) { asked = len(p.calls) > 0 })
			h.orcaBots.mu.Lock()
			defer h.orcaBots.mu.Unlock()
			return asked && len(h.orcaBots.reading) == 0
		})
	}
	online(true)
	read()
	if ids := toldOf(h, &seen); len(ids) != 0 {
		t.Fatalf("back before anybody noticed: told of %v", ids)
	}

	online(false)
	h.discoverOrcaBots(t.Context())
	if ids := toldOf(h, &seen); !slices.Equal(ids, both) {
		t.Fatalf("offline: told of %v", ids)
	}
	if got := statuses(); len(got) != 2 || got["Helper"] != proto.BotUnavailable || got["Nightly"] != proto.BotUnavailable {
		t.Fatalf("offline: %v", got)
	}
	for _, st := range h.agents.Statuses(t.Context()) { // an error would have the apps say that a bot cannot be listed
		if st.Error != "" || st.Providers[0].Available {
			t.Errorf("offline: a listed bot's source says %+v", st)
		}
	}
	h.discoverOrcaBots(t.Context())
	if ids := toldOf(h, &seen); len(ids) != 0 {
		t.Fatalf("still offline: told of %v", ids)
	}

	online(true)
	read()
	if got := statuses(); got["Helper"] != proto.BotNeedsYou || got["Nightly"] != proto.BotWorking {
		t.Fatalf("back online: %v", got)
	}
	if ids := toldOf(h, &seen); !slices.Equal(ids, both) {
		t.Fatalf("back online: told of %v", ids)
	}
}

// A node that says its bots changed has them read at once, not at the next look. Any other event is still left to the hub.
func TestOrcaBotsAreReadWhenTheirNodeSaysSo(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	h.initAgents()
	h.discoverOrcaBots(t.Context())
	peer.set(func(p *orcaBotsPeer) { p.roster.Bots[0].Paused, p.roster.Bots[0].NeedsYou = true, 0 })
	if !h.NodeEvent("machine-b", proto.EventOrcaBotsChanged, json.RawMessage(`{}`)) {
		t.Fatal("the event went on to the hub")
	}
	if h.NodeEvent("machine-b", "sessions.revs", json.RawMessage(`{}`)) {
		t.Fatal("another event was kept from the hub")
	}
	eventually(t, 5*time.Second, "the pause in the row", func() bool {
		list, err := h.agents.Sessions(t.Context(), botSource("bot-1", "Helper"), "")
		return err == nil && len(list) == 1 && list[0].Bot.Status == proto.BotPaused
	})
	h.NodeEvent("machine-gone", proto.EventOrcaBotsChanged, json.RawMessage(`{}`)) // a computer nobody knows: nothing
}

// An endpoint registered by hand for a bot has the same row, also with discovery off, when only such bots are read; one
// for a session keeps asking its computer and has no `bot`. When the bot's Orca stops, the first says so.
func TestOrcaBotRegisteredByHandHasTheSameRow(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	peer.set(func(p *orcaBotsPeer) { p.roster = twoBots() })
	h.cfg.Bots.Discovery = "off"
	h.cfg.Bots.Endpoints = []agents.BotRegistration{{ID: "mine", Provider: "orca", Title: "My helper", MachineID: "machine-b", BotID: "bot-1"}}
	h.initAgents()
	h.discoverOrcaBots(t.Context())
	list, err := h.agents.Sessions(t.Context(), "", "")
	if err != nil || len(list) != 1 || list[0].Title != "My helper" || list[0].Bot == nil || list[0].Bot.Status != proto.BotNeedsYou || list[0].Bot.SessionID != "persona-1" {
		t.Fatalf("rows %+v %v", list, err)
	}
	if len(h.orcaBots.found) != 0 || len(h.orcaBots.held) != 1 {
		t.Fatalf("discovery is off: found %v, kept %v", h.orcaBots.found, h.orcaBots.held)
	}
	peer.set(func(p *orcaBotsPeer) { p.roster = proto.OrcaBotRoster{Running: false} })
	h.discoverOrcaBots(t.Context())
	if list, err = h.agents.Sessions(t.Context(), "bot_mine", ""); err != nil || len(list) != 1 || list[0].Bot.Status != proto.BotUnavailable || list[0].CanSend {
		t.Fatalf("after Orca stopped: %+v %v", list, err)
	}

	h, peer = orcaBotsManager(t, true)
	h.cfg.Bots.Discovery = "off"
	h.cfg.Bots.Endpoints = []agents.BotRegistration{{ID: "chat", Provider: "orca", Title: "One chat", MachineID: "machine-b", SessionID: "chat-home"}}
	h.initAgents()
	done, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	h.orcaBotsLoop(done) // nobody wants a bot: it returns at once
	h.discoverOrcaBots(t.Context())
	if done.Err() != nil || slices.ContainsFunc(peer.calls, func(c string) bool { return strings.HasPrefix(c, "agentbot.roster") }) {
		t.Fatalf("with discovery off and no bot registered the computer was asked: %v", peer.calls)
	}
}

// An older node's roster has none of the new facts: its bots' rows say what it knows, and no more.
func TestOrcaBotRowsWithAnOlderNode(t *testing.T) {
	h, _ := orcaBotsManager(t, true) // helperRoster is what a node before #41188 answers
	h.initAgents()
	h.discoverOrcaBots(t.Context())
	list, err := h.agents.Sessions(t.Context(), "", "")
	if err != nil || len(list) != 1 || list[0].Bot == nil {
		t.Fatalf("rows %+v %v", list, err)
	}
	if got, want := string(mustJSON(list[0].Bot)), `{"botId":"bot-1","machineId":"machine-b","machineName":"Machine B","agent":"claude","purpose":"Tidies the workspace.",`+
		`"status":"needs_you","needsYou":1,"openItems":1}`; got != want {
		t.Errorf("bot %s, want %s", got, want)
	}
}

// A bot's chats are offered, read, opened and started while its computer's node says it can. Only the owner's own apps
// with full access start or open one: a device that reads and answers, a pairing token and an extension do neither, and an
// extension does not read them either. A partial read, as the assistant's send makes, takes the offer from nobody.
func TestOrcaBotChatRoutes(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	roster := twoBots()
	roster.Chats = true
	roster.Bots[0].Waiting = []proto.OrcaBotWaiting{{ID: "i1/e1", SessionID: "side-1", ChatTitle: "Paint", Ask: "Merge **it**?", LastActiveMs: 9},
		{ID: "chat/c9", SessionID: "old-1", Closed: true, OnlyInOrca: true}}
	peer.set(func(p *orcaBotsPeer) { p.roster = roster })
	h.initAgents()
	mux := http.NewServeMux()
	h.agentRoutes(mux)
	h.discoverOrcaBots(t.Context())
	path := "/api/v1/agents/sessions/" + botSource("bot-1", "Helper") + ":endpoint"
	bot := func() map[string]any {
		b, _ := botRows(t, mux, "/api/v1/agents/sessions")["Helper"]["bot"].(map[string]any)
		return b
	}
	want := `[{"ask":"Merge it?","chatTitle":"Paint","id":"i1/e1","sessionId":"side-1"},{"closed":true,"id":"chat/c9","sessionId":"old-1","terminalOnly":true}]`
	if b := bot(); b["chatsAvailable"] != true || string(mustJSON(b["waiting"])) != want {
		t.Fatalf("the row says %s, want waiting %s", mustJSON(b), want)
	}
	h.foundOrcaBots("machine-b", &proto.OrcaBotRoster{Running: true, Bots: roster.Bots[:1]}, false)
	if b := bot(); b["chatsAvailable"] != true {
		t.Errorf("after a partial read: %s", mustJSON(b))
	}
	body := `{"machineId":"machine-b","botId":"bot-1","clientId":"00000000-0000-4000-8000-00000000000a","chatId":"c4"}`
	as := func(p principal, method, path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		mux.ServeHTTP(rec, req.WithContext(withPrincipal(req.Context(), p)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	for name, tc := range map[string]struct {
		who         principal
		read, write int
		canCreate   bool
	}{
		"the owner's app":                      {principal{ID: "phone", Role: roleFull}, 200, 200, true},
		"a device that only reads and answers": {principal{ID: "watch", Role: roleAnswer}, 200, 403, false},
		"a pairing token":                      {principal{ID: "guest", Role: roleFull, Paired: true}, 200, 403, false},
		"an extension":                         {principal{ID: "extension:x", Role: roleFull, Extension: "x"}, 403, 403, false},
	} {
		peer.set(func(p *orcaBotsPeer) { p.calls = nil })
		code, out := as(tc.who, "GET", path+"/chats", "")
		if code != tc.read || code == 200 && (out["canCreate"] != tc.canCreate || out["botId"] != "bot-1" || out["machineId"] != "machine-b") {
			t.Errorf("%s reads: %d %v", name, code, out)
		}
		for _, to := range []string{"/chats", "/chats/open"} {
			code, out := as(tc.who, "POST", path+to, body)
			if code != tc.write || code == 200 && (out["chatId"] != "c4" || out["sessionId"] != "old-1") {
				t.Errorf("%s posts to %s: %d %v", name, to, code, out)
			}
		}
		if wrote := strings.Contains(strings.Join(peer.calls, "\n"), "agentbot.chat."); wrote != (tc.write == 200) {
			t.Errorf("%s: the computer was asked %v", name, peer.calls)
		}
	}
	if code, out := as(principal{ID: "phone", Role: roleFull}, "POST", path+"/chats", strings.Replace(body, "bot-1", "bot-2", 1)); code != 409 || out["code"] != agents.BotChatConflict {
		t.Errorf("another bot's chat: %d %v", code, out)
	}
	peer.set(func(p *orcaBotsPeer) { p.roster.Chats = false }) // an older Link, or one whose engine is not Orca any more
	h.discoverOrcaBots(t.Context())
	if b := bot(); b["chatsAvailable"] != nil {
		t.Errorf("offered by a computer that has it no more: %s", mustJSON(b))
	}
	if code, out := do(t, mux, "GET", path+"/chats", ""); code != 404 || out["code"] != agents.BotChatUnsupported {
		t.Errorf("read there: %d %v", code, out)
	}
}
