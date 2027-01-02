package devices

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// tellsRules is tellsNode for the rules alone.
func (m *Machine) tellsRules(rules []string) (told func(err error)) {
	return m.tellsNode(map[string]any{"agent_dirs_blocked": rules})
}

// A computer goes by the list that it confirmed last. One that did not go out changes nothing. One that was given up on may still be taken up, after
// a later one too: nobody can be sure of any but the same one then, until the computer connects again.
func TestWhichListAComputerGoesBy(t *testing.T) {
	lost, unsent := errors.New("no answer"), rpc.NotSent(errors.New("offline"))
	type call struct {
		list []string
		err  error
	}
	a, b := []string{"/a"}, []string{"/b"}
	for what, tc := range map[string]struct {
		calls    []call
		is, only []string
	}{
		"nothing was told":                         {},
		"one is confirmed":                         {calls: []call{{a, nil}}, is: a, only: a},
		"none is a list too":                       {calls: []call{{[]string{}, nil}}, is: []string{}, only: []string{}},
		"one that could not be read":               {calls: []call{{a, nil}, {nil, nil}}},
		"a later one":                              {calls: []call{{a, nil}, {b, nil}}, is: b, only: b},
		"a later one that did not go out":          {calls: []call{{a, nil}, {b, unsent}}, is: a, only: a},
		"a later one without an answer":            {calls: []call{{a, nil}, {b, lost}}},
		"one after one without an answer":          {calls: []call{{a, lost}, {b, nil}}, is: b},
		"the same after one without an answer":     {calls: []call{{a, lost}, {a, nil}}, is: a, only: a},
		"one that could not be read got no answer": {calls: []call{{nil, lost}, {a, nil}}, is: a, only: a},
	} {
		var l toldList
		for _, c := range tc.calls {
			l.told(l.tells(c.list), c.err)
		}
		if got := l.is; (got == nil) != (tc.is == nil) || got != nil && !slices.Equal(*got, tc.is) {
			t.Errorf("%s: it confirmed %v, want %v", what, got, tc.is)
		}
		if got := l.only(l.is); (got == nil) != (tc.only == nil) || got != nil && !slices.Equal(*got, tc.only) {
			t.Errorf("%s: it goes by %v alone, want %v", what, got, tc.only)
		}
	}
	var l toldList
	earlier, later := l.tells(a), l.tells(b)
	l.told(later, nil)
	l.told(earlier, nil)
	if l.is != later {
		t.Errorf("an earlier call ended after a later one: it confirmed %v", l.is)
	}
	if was := l.is; l.only(was) == nil || l.only(nil) != nil || l.only(earlier) != nil {
		t.Error("it went by another one before")
	}
}

// homeNamed is a roster that names the Home Chat of the bot b1 by its session too, and not where that runs.
func homeNamed(session wireids.SessionID) proto.OrcaBotRoster {
	return proto.OrcaBotRoster{Running: true, Bound: true, Bots: []proto.OrcaBot{{BotID: "b1", Name: "Helper", HomeSessionID: "orca-new", SessionID: session}}}
}

// A computer names a Home Chat that it goes on listing whatever the rules say, which is no word that the bot is free. So a bot is free by its session
// alone only when the computer has confirmed which sessions those are, has gone by that from the question to the answer, and cannot go by others.
func TestASessionThatMayBeKeptFreesNoBot(t *testing.T) {
	d := newTestDevices(t)
	d.opts.Store = newMemStore()
	m := offlineMachine(d, "mac", "Studio Mac")
	m.takeRows(botNode().sessions())
	block(t, m, "/private")
	m.tellsRules([]string{"/private"})(nil)
	ask := func() func(json.RawMessage) { return m.asksRoster("agentbot.roster", nil) }
	keeps := func(ids ...string) func(error) {
		return m.tellsNode(map[string]any{"keep_sessions": append([]string{}, ids...)})
	}
	named, _ := json.Marshal(homeNamed("its"))
	want := func(what, chats string) {
		t.Helper()
		if got := blockedNow(d, "mac"); got != chats {
			t.Errorf("%s: %s are blocked, want %s", what, got, chats)
		}
	}
	const all = "[home side]"
	ask()(saidRoster(true))
	ask()(named)
	want("nobody knows which are kept", all)
	told := keeps()
	ask()(named)
	want("it has not confirmed that", all)
	slow := ask()
	told(nil)
	slow(named)
	want("it confirmed that after the question", all)
	slow = ask()
	keeps("other")(nil)
	slow(named)
	want("that changed before the answer", all)
	m.tellsNode(map[string]any{"keep_sessions": json.RawMessage(`[]`)})(nil)
	ask()(named)
	want("the hub told it, and nobody here looked what", all)
	keeps("its")(nil)
	ask()(named)
	want("it is kept", all)
	keeps("other")(errors.New("no answer"))
	keeps()(nil)
	ask()(named)
	want("an earlier one may still be taken up", all)
	m.tellsRules([]string{"/earlier"})(errors.New("no answer"))

	m.botChats.connects() // what it was told before does not come any more
	m.tellsRules([]string{"/private"})(nil)
	keeps("another")(nil)
	ask()(saidRoster(true))
	want("it is blocked", all)
	ask()(named)
	want("it is none of those that are kept", "[]")
}

// The same over a connection, with what the manager tells of the sessions that are kept: a bot stays blocked while the manager does not know them yet,
// while its Home Chat is one, and by an answer from before that changed. It is free by the next one. Ordinary sessions are told all the while.
func TestAKeptHomeChatIsLetGo(t *testing.T) {
	for door, read := range rosterDoors {
		synctest.Test(t, func(t *testing.T) {
			up := make(chan struct{})
			close(up)
			r := newRestNode(t, newMemStore(), "mac", up, map[string]string{"bots": "/work/site", "plain": "/work/site"})
			t.Cleanup(func() { later(time.Minute) })
			later(time.Second)
			helpersChat(r.m)
			blockAll(t, r.m, "/private")
			later(time.Second)
			want := func(what, chats string) {
				t.Helper()
				if got := r.keptBack(); got != chats {
					t.Errorf("%s door, %s: %q are kept back, want %q", door, what, got, chats)
				}
			}
			named := homeNamed("its")
			r.says(read, true, proto.OrcaBot{BotID: "b1", Name: "Helper", Blocked: true, HomeSessionID: proto.OrcaHomeWithheld})
			want("it is blocked", "bots")
			r.says(read, true, named.Bots...)
			want("the manager does not know which are kept", "bots")
			r.d.SetKeep(map[string][]string{"mac": {"its"}})
			later(time.Second)
			r.says(read, true, named.Bots...)
			want("it is kept", "bots")
			slow := r.m.asksRoster("agentbot.roster", nil)
			r.d.SetKeep(map[string][]string{"mac": {"other"}})
			later(time.Second)
			raw, _ := json.Marshal(named)
			slow(raw)
			want("it is let go before the answer", "bots")
			r.node.drop()
			later(time.Minute)
			want("the computer connects again", "bots")
			r.says(read, true, named.Bots...)
			want("it is let go before the question", "")
		})
	}
}

// What was kept of a bot cannot be read as the manager starts, and its computer says meanwhile how the bot is. That counts on top of what was kept
// once it can be read, without another word from the computer, is written down, and holds over a reconnect and for the next manager while the
// computer is away. What is no word on the bot takes nothing back. The same bot and chats on another computer, which says that it is blocked there,
// go by that one alone, and ordinary sessions are told all the while.
func TestWhatIsHeardBeforeTheBookIsReadCounts(t *testing.T) {
	closed := proto.OrcaBot{Blocked: true, HomeSessionID: proto.OrcaHomeWithheld}
	free := proto.OrcaBot{HomeSessionID: "orca-new"}
	home := proto.OrcaBot{Blocked: true, HomeSessionID: proto.OrcaHomeWithheld, Folder: "/bots/helper"}
	moved := proto.OrcaBot{HomeSessionID: "orca-new", Folder: "/bots/new"}
	linked := proto.OrcaBot{Blocked: true, HomeSessionID: proto.OrcaHomeWithheld, Folder: "/bots/linked"}
	for what, tc := range map[string]struct {
		before, says []proto.OrcaBot
		want         string
	}{
		"it is free":                            {before: []proto.OrcaBot{closed}, says: []proto.OrcaBot{free}},
		"it is free, each time":                 {before: []proto.OrcaBot{closed}, says: []proto.OrcaBot{free, free, free}},
		"it is blocked, and then free":          {before: []proto.OrcaBot{closed}, says: []proto.OrcaBot{closed, free}},
		"it is free, and then blocked":          {before: []proto.OrcaBot{closed}, says: []proto.OrcaBot{free, closed}, want: "bots"},
		"it is free, and then cannot be found":  {before: []proto.OrcaBot{closed}, says: []proto.OrcaBot{free, {HomeSessionID: proto.OrcaHomeWithheld}}},
		"it cannot be found":                    {before: []proto.OrcaBot{closed}, says: []proto.OrcaBot{{HomeSessionID: proto.OrcaHomeWithheld}}, want: "bots"},
		"nothing":                               {before: []proto.OrcaBot{closed}, want: "bots"},
		"it moved out of a blocked folder":      {before: []proto.OrcaBot{home}, says: []proto.OrcaBot{moved}},
		"it moved out, behind a link":           {before: []proto.OrcaBot{linked}, says: []proto.OrcaBot{moved}},
		"it moved into a blocked folder":        {before: []proto.OrcaBot{moved}, says: []proto.OrcaBot{home}, want: "bots"},
		"it moved into one, behind a link":      {before: []proto.OrcaBot{moved}, says: []proto.OrcaBot{linked}, want: "bots"},
		"it moved out of one and into another":  {before: []proto.OrcaBot{home}, says: []proto.OrcaBot{moved, closed}, want: "bots"},
		"it moved out, having been kept as two": {before: []proto.OrcaBot{home, closed}, says: []proto.OrcaBot{moved}},
	} {
		for door, read := range rosterDoors {
			t.Run(what+", by "+door+" door", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					st, up, folders := &unreadStore{memStore: newMemStore(), only: botChatsKey("")}, make(chan struct{}), map[string]string{"bots": "/work/site", "plain": "/work/site"}
					close(up)
					says := func(r *restNode, bot proto.OrcaBot) {
						t.Helper()
						bot.BotID, bot.Name = "b1", "Helper"
						r.says(read, true, bot)
					}
					want := func(when string, r *restNode, chats string) {
						t.Helper()
						if got := r.keptBack(); got != chats {
							t.Errorf("%s: %q are kept back on %s, want %q", when, got, r.m.cfg.ID, chats)
						}
					}
					t.Cleanup(func() { later(time.Minute) })
					for _, id := range []string{"mac", "win"} {
						r := newRestNode(t, st, id, up, folders)
						later(time.Second)
						helpersChat(r.m)
						blockAll(t, r.m, "/private", "/bots/helper")
						later(time.Second)
						for _, bot := range tc.before {
							says(r, bot)
						}
					}

					st.unread.Store(true)
					mac, win := newRestNode(t, st, "mac", up, folders), newRestNode(t, st, "win", up, folders)
					later(time.Second)
					for _, bot := range tc.says {
						says(mac, bot)
					}
					says(win, closed)
					want("nothing can be read", mac, "")
					st.unread.Store(false)
					later(botChatsAgain)
					want("it is read", mac, tc.want)
					want("it is read", win, "bots")
					later(time.Second)
					away := make(chan struct{})
					want("for the next manager, the computer away", newRestNode(t, st, "mac", away, folders), tc.want)
					want("for the next manager, the computer away", newRestNode(t, st, "win", away, folders), "bots")
					mac.node.drop()
					later(time.Minute)
					want("the computer connects again", mac, tc.want)
				})
			})
		}
	}
}

// A roster and a list say where a bot lives while what was kept cannot be read. The later one of them counts once it can. A roster that says the same
// as the one before is not held on to twice.
func TestTheLaterWordCountsOnceTheBookIsRead(t *testing.T) {
	for _, rosterLast := range []bool{false, true} {
		st := &unreadStore{memStore: newMemStore()}
		book, _ := json.Marshal(botChatBook{Chats: map[string]botChat{"old": {Bot: proto.BotRef{ID: "b1"}, Folder: "/work/site"}}, Homes: map[proto.BotID]string{"b1": "/bots/first"}})
		rules, _ := json.Marshal([]proto.HiddenAgentDir{{Pattern: "/bots/helper", Enabled: true, Action: proto.AgentDirBlock}})
		st.kv = map[string]json.RawMessage{botChatsKey("mac"): book, hiddenAgentDirsKey("mac"): rules}
		d := newTestDevices(t)
		d.opts.Store = st
		m := offlineMachine(d, "mac", "Studio Mac")
		if !d.BlocksAgentFolder("mac", "/bots/helper") {
			t.Fatal("the rule is read")
		}
		st.unread.Store(true)
		says := []func(){
			func() {
				for range 3 {
					m.asksRoster("agentbot.roster", nil)(json.RawMessage(`{"running":true,"bots":[{"bot_id":"b1","name":"Helper","folder":"/bots/helper"}]}`))
				}
			},
			func() {
				row := proto.Session{SessionID: "home", Cwd: "/bots/new"}
				row.SetBot(&proto.BotRef{ID: "b1", Name: "Helper", Home: true})
				m.takeRows([]proto.Session{row})
			}}
		if rosterLast {
			slices.Reverse(says)
		}
		for _, say := range says {
			say()
		}
		m.botChats.mu.Lock()
		if held := len(m.botChats.early); held != 1 {
			t.Errorf("the roster last %t: %d rosters are held on to", rosterLast, held)
		}
		m.botChats.readAgain = time.Time{}
		m.botChats.mu.Unlock()
		st.unread.Store(false)
		want := "[]"
		if rosterLast {
			want = "[home old]"
		}
		if got := blockedNow(d, "mac"); got != want {
			t.Errorf("the roster last %t: %s are blocked, want %s", rosterLast, got, want)
		}
	}
}
