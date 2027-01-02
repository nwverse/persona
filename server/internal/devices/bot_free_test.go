package devices

import (
	"encoding/json"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// helpersChat has m know a chat of the bot b1 by a list.
func helpersChat(m *Machine) {
	row := proto.Session{SessionID: "bots", Cwd: "/work/site"}
	row.SetBot(&proto.BotRef{ID: "b1", Name: "Helper"})
	m.takeRows([]proto.Session{row, {SessionID: "plain", Cwd: "/work/site"}})
}

// A roster without blocked is no word that the bot is free: the computer says the same of one that it cannot find, as after it was started again,
// and an older one does not know the field. What it said before stands then, by either door, after a reconnect and for the next manager. It is
// when it names the Home Chat, which it withholds of a bot that it cannot find. Without a word before nothing is kept back for any of that.
func TestARosterThatDoesNotSayThatABotIsFree(t *testing.T) {
	free := proto.OrcaBot{BotID: "b1", Name: "Helper", HomeSessionID: "orca-new"}
	none := map[string]struct {
		asked string
		bot   proto.OrcaBot
		older bool // one that does not say that it went by the question either
	}{
		"it cannot find the bot":                          {bot: proto.OrcaBot{HomeSessionID: proto.OrcaHomeWithheld}},
		"the bot has no Home Chat":                        {},
		"an older one":                                    {bot: proto.OrcaBot{HomeSessionID: "orca-new"}, older: true},
		"an older one that withholds the Home Chat":       {bot: proto.OrcaBot{HomeSessionID: proto.OrcaHomeWithheld, Folder: "/linked/helper"}},
		"the manager binds the Home Chat":                 {asked: `{"bound":["orca-new"]}`, bot: proto.OrcaBot{HomeSessionID: "orca-new"}},
		"it goes on listing the Home Chat whatever holds": {bot: proto.OrcaBot{HomeSessionID: "orca-new", SessionID: "kept"}},
	}
	for what, says := range none {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st, up := newMemStore(), make(chan struct{})
				close(up)
				folders := map[string]string{"bots": "/work/site", "plain": "/work/site"}
				r := newRestNode(t, st, "mac", up, folders)
				t.Cleanup(func() { later(time.Minute) })
				later(time.Second)
				r.d.SetKeep(map[string][]string{"mac": {"kept"}})
				helpersChat(r.m)
				block(t, r.m, "/private")
				later(time.Second)
				roster := func(r *restNode) {
					t.Helper()
					says.bot.BotID, says.bot.Name = "b1", "Helper"
					r.mu.Lock()
					r.bots = proto.OrcaBotRoster{Running: true, Bound: !says.older, Bots: []proto.OrcaBot{says.bot}}
					r.mu.Unlock()
					if _, err := r.d.CallNode(t.Context(), "mac", "agentbot.roster", json.RawMessage(says.asked)); err != nil {
						t.Fatal(err)
					}
					if _, err := r.d.Call(t.Context(), devicewire.NodeCall{MachineID: "mac", Method: "agentbot.roster", Params: json.RawMessage(says.asked), TimeoutMS: 2000}); err != nil {
						t.Fatal(err)
					}
					later(time.Second)
				}
				kept := func(when string, r *restNode, want string) {
					t.Helper()
					if got := r.keptBack(); got != want {
						t.Errorf("%s, %s: %q are kept back, want %q", what, when, got, want)
					}
				}
				roster(r)
				kept("and nothing was known before", r, "")
				for door, read := range rosterDoors {
					r.says(read, true, proto.OrcaBot{BotID: "b1", Name: "Helper", Blocked: true, HomeSessionID: proto.OrcaHomeWithheld})
					kept("blocked by "+door+" door", r, "bots")
					roster(r)
					kept("after that", r, "bots")
				}
				r.node.drop()
				later(time.Minute)
				roster(r)
				kept("after a reconnect", r, "bots")
				next := newRestNode(t, st, "mac", up, folders)
				later(time.Second)
				next.d.SetKeep(map[string][]string{"mac": {"kept"}})
				roster(next)
				kept("for the next manager", next, "bots")
				for door, read := range rosterDoors {
					next.says(read, true, proto.OrcaBot{BotID: "b1", Name: "Helper", Blocked: true, HomeSessionID: proto.OrcaHomeWithheld})
					next.says(read, true, free)
					kept("and it is free by "+door+" door", next, "")
				}
			})
		})
	}
}

// What frees a bot is a Home Chat that its computer names as it knows where that runs. One that is named whatever the rules say does with the
// folder that it runs in, and one that the manager binds by its Persona session too.
func TestWhatFreesABot(t *testing.T) {
	binds, kept := []proto.OrcaRef{"bound"}, &[]string{"kept"}
	for what, tc := range map[string]struct {
		bot     proto.OrcaBot
		older   bool
		unknown bool // which are kept
		want    bool
	}{
		"named":                           {bot: proto.OrcaBot{HomeSessionID: "home"}, want: true},
		"listed":                          {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "chat"}, want: true},
		"listed, with its folder":         {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "chat", Folder: "/work"}, want: true},
		"bound and listed":                {bot: proto.OrcaBot{HomeSessionID: "bound", SessionID: "chat"}, want: true},
		"kept, with its folder":           {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "kept", Folder: "/work"}, want: true},
		"kept":                            {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "kept"}},
		"listed, maybe as it is kept":     {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "chat"}, unknown: true},
		"the same, with its folder":       {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "chat", Folder: "/work"}, unknown: true, want: true},
		"named, and it has no session":    {bot: proto.OrcaBot{HomeSessionID: "home"}, unknown: true, want: true},
		"bound, with its folder":          {bot: proto.OrcaBot{HomeSessionID: "bound", Folder: "/work"}, want: true},
		"bound":                           {bot: proto.OrcaBot{HomeSessionID: "bound"}},
		"withheld":                        {bot: proto.OrcaBot{HomeSessionID: proto.OrcaHomeWithheld}},
		"none":                            {},
		"blocked":                         {bot: proto.OrcaBot{HomeSessionID: "home", Blocked: true}},
		"named by an older one":           {bot: proto.OrcaBot{HomeSessionID: "home"}, older: true},
		"listed by an older one, as ever": {bot: proto.OrcaBot{HomeSessionID: "home", SessionID: "chat", Folder: "/work"}, older: true},
	} {
		kept := kept
		if tc.unknown {
			kept = nil
		}
		if got := freeBot(tc.bot, !tc.older, binds, kept); got != tc.want {
			t.Errorf("%s: free %t", what, got)
		}
	}
}

// A bot is known to live in a blocked folder, and moves into another one while its Home Chat is not listed. Where it was known to live is no
// reason any more that can be told from the others: with the rule on that lifted and the other one standing its chats stay back, while the
// computer is away too. They are told again once the computer finds it free, and when both rules are lifted.
func TestAnEarlierHomeIsNotWhyABotIsBlocked(t *testing.T) {
	for door, read := range rosterDoors {
		for _, away := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s door, away %t", door, away), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					st, up := newMemStore(), make(chan struct{})
					close(up)
					folders := map[string]string{"bots": "/work/site", "plain": "/work/site"}
					r := newRestNode(t, st, "mac", up, folders)
					t.Cleanup(func() { later(time.Minute) })
					later(time.Second)
					helpersChat(r.m)
					blockAll(t, r.m, "/bots/helper", "/private")
					later(time.Second)
					want := func(what, chats string) {
						t.Helper()
						if got := r.keptBack(); got != chats {
							t.Errorf("%s door, away %t, %s: %q are kept back, want %q", door, away, what, got, chats)
						}
					}
					closed := proto.OrcaBot{BotID: "b1", Name: "Helper", Blocked: true, HomeSessionID: proto.OrcaHomeWithheld}
					known := closed
					known.Folder = "/bots/helper"
					r.says(read, true, known)
					want("it lives in the one", "bots")
					r.says(read, true, closed)
					want("it lives in the other", "bots")
					if away { // another manager, whose computer does not connect
						r = newRestNode(t, st, "mac", make(chan struct{}), folders)
					}
					blockAll(t, r.m, "/private")
					later(time.Second)
					want("the rule on the one is lifted", "bots")
					if !away {
						r.says(read, true, closed)
						want("and its computer says so again", "bots")
						r.says(read, true, proto.OrcaBot{BotID: "b1", Name: "Helper", HomeSessionID: "orca-new"})
						want("it is free", "")
						r.says(read, true, closed)
					}
					blockAll(t, r.m)
					want("both are lifted", "")
					blockAll(t, r.m, "/later")
					want("a later rule", "")
				})
			})
		}
	}
}

// The rules cannot be read as the computer connects, so it is told none and keeps those that it has: that it took that is no word that it goes by
// an empty list. When none blocks by then, what it says of its bots does not count, and what was known stands for when the rule is back.
func TestRulesThatCouldNotBeReadAreNotNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, up := &unreadStore{memStore: newMemStore()}, make(chan struct{})
		close(up)
		folders := map[string]string{"bots": "/work/site", "plain": "/work/site"}
		r := newRestNode(t, st, "mac", up, folders)
		t.Cleanup(func() { later(time.Minute) })
		later(time.Second)
		helpersChat(r.m)
		blockAll(t, r.m, "/private")
		later(time.Second)
		closed := proto.OrcaBot{BotID: "b1", Name: "Helper", Blocked: true, HomeSessionID: proto.OrcaHomeWithheld}
		r.says(rosterDoors["the manager's"], true, closed)
		if got := r.keptBack(); got != "bots" {
			t.Fatalf("%q are kept back", got)
		}
		blockAll(t, r.m)
		later(time.Second)

		st.unread.Store(true)
		next := newRestNode(t, st, "mac", up, folders) // its computer still has the rule
		later(time.Second)
		if _, err := next.m.blockingRules(t.Context()); err == nil {
			t.Fatal("the rules were read")
		}
		st.unread.Store(false)
		later(time.Minute)
		for range 2 {
			next.says(rosterDoors["the manager's"], true, closed)
		}
		if got := next.keptBack(); got != "" {
			t.Errorf("no rule blocks: %q are kept back", got)
		}
		blockAll(t, next.m, "/private")
		if got := next.keptBack(); got != "bots" {
			t.Errorf("the rule is back: %q are kept back", got)
		}
	})
}
