package devices

import (
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// blockAll has m's rules block folders, and no other.
func blockAll(t *testing.T, m *Machine, folders ...string) {
	t.Helper()
	var rules []proto.HiddenAgentDir
	for _, folder := range folders {
		rules = append(rules, proto.HiddenAgentDir{Pattern: folder, Enabled: true, Action: proto.AgentDirBlock})
	}
	if _, err := m.editHiddenAgentDirs(t.Context(), func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return rules, nil }); err != nil {
		t.Fatal(err)
	}
}

// saidRoster is a roster as the computer answers it while the Home Chat of the bot b1 is not listed, and it knows itself where that runs: the bot
// is blocked or not, and not where it lives.
func saidRoster(blocked bool) json.RawMessage {
	bot := proto.OrcaBot{BotID: "b1", Name: "Helper", Blocked: blocked, HomeSessionID: "orca-new"}
	if blocked {
		bot.HomeSessionID = proto.OrcaHomeWithheld
	}
	raw, _ := json.Marshal(proto.OrcaBotRoster{Running: true, Bound: true, Bots: []proto.OrcaBot{bot}})
	return raw
}

// A computer says that a bot is blocked and not where it lives, as its Home Chat is not listed. Its known chats are kept back then, as its row is,
// by either door that the roster is asked for. That is of this bot, by its id, on this computer: a bot of the same name, of which the computer
// keeps back the Home Chat alone, ordinary sessions and the same ids on another computer are told. It holds without a further word, over a
// reconnect and for the next manager. The computer takes it back when the bot moved out, also without a folder, and the lift does at once.
// Another rule does not bring it back, the same one does. The apps are told of it once.
func TestABotThatItsComputerSaysIsBlocked(t *testing.T) {
	for door, read := range rosterDoors {
		synctest.Test(t, func(t *testing.T) {
			folders := func() map[string]string {
				return map[string]string{"bots": "/work/site", "earlier home": "/bots/old", "namesake's": "/work/site", "plain": "/work/site"}
			}
			chat := func(session string, bot proto.BotID, folder string, home bool) proto.Session {
				s := proto.Session{SessionID: session, Cwd: folder}
				s.SetBot(&proto.BotRef{ID: bot, Name: "Helper", Home: home})
				return s
			}
			st, up := newMemStore(), make(chan struct{})
			r, other := newRestNode(t, st, "mac", up, folders()), newRestNode(t, st, "win", up, folders())
			t.Cleanup(func() { later(time.Minute) })
			var told atomic.Int32
			r.d.opts.HiddenAgentDirsChanged = func(string) { told.Add(1) }
			close(up)
			later(time.Second)
			bots := func(b1 proto.OrcaBot) []proto.OrcaBot {
				b1.BotID, b1.Name = "b1", "Helper"
				return []proto.OrcaBot{b1, {BotID: "b2", Name: "Helper", HomeSessionID: proto.OrcaHomeWithheld}}
			}
			closed := proto.OrcaBot{Blocked: true, HomeSessionID: proto.OrcaHomeWithheld}
			for _, n := range []*restNode{r, other} {
				block(t, n.m, "/private/helper")
				n.m.takeRows([]proto.Session{chat("bots", "b1", "/work/site", false), chat("earlier home", "b1", "/bots/old", true), chat("namesake's", "b2", "/work/site", false)})
				n.learns()
				later(time.Second)
				n.says(read, true, bots(proto.OrcaBot{Folder: "/bots/old"})...)
				n.want(door+" door: it lives where no rule holds", "", "")
			}
			const its = "bots earlier home"
			told.Store(0)
			r.says(read, true, bots(closed)...)
			r.questions() // whose the others are
			r.want(door+" door: it is blocked, and nobody says where it lives", "", its)
			r.says(read, true, bots(closed)...)
			r.want(door+" door: the same roster again", "", its)
			if got := told.Load(); got != 1 {
				t.Errorf("%s door: the apps are told %d times", door, got)
			}
			next := newRestNode(t, st, "mac", make(chan struct{}), folders())
			next.learns()
			next.want(door+" door: the next manager, the computer away", "", its)
			r.says(read, false)
			r.want(door+" door: Orca does not run", "", its)
			r.says(read, true)
			r.want(door+" door: it is not in the roster", "", its)
			r.node.drop()
			later(time.Minute)
			r.learns()
			later(time.Second)
			r.questions()
			r.want(door+" door: the computer connects again", "", its)
			other.want(door+" door: the same ids on another computer", "", "")

			r.says(read, true, bots(proto.OrcaBot{HomeSessionID: "orca-new"})...)
			r.want(door+" door: it is not blocked any more", "", "")
			r.says(read, true, bots(closed)...)
			r.want(door+" door: it is again", "", its)
			block(t, r.m, "")
			r.want(door+" door: lifted", "", "")
			block(t, r.m, "/elsewhere")
			r.want(door+" door: another rule", "", "")
			block(t, r.m, "/private/helper")
			r.want(door+" door: the same rule again", "", its)
			r.says(read, true, bots(proto.OrcaBot{Folder: "/bots/old", HomeSessionID: "orca-home"})...)
			r.want(door+" door: it lives where no rule holds again", "", "")
			if sent := r.node.sent(); len(sent) != 0 {
				t.Errorf("%s door: sent %v", door, sent)
			}
		})
	}
}

// The word that a bot is blocked is kept with the rules of then. Any of them may be the reason, so it holds while one of them stands. The
// computer rules out those that it goes by when it says that the bot is not blocked. A rule that came later is never the reason. Where the
// roster itself has the bot in a blocked folder, the rule on that is.
func TestTheWordOfABlockedBotGoesByTheRulesOfThen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, map[string]string{"bots": "/work/site"})
		t.Cleanup(func() { later(time.Minute) })
		later(time.Second)
		row := proto.Session{SessionID: "bots", Cwd: "/work/site"}
		row.SetBot(&proto.BotRef{ID: "b1", Name: "Helper"})
		r.m.takeRows([]proto.Session{row})
		rules := func(folders ...string) { t.Helper(); blockAll(t, r.m, folders...); later(time.Second) }
		says := func(blocked bool) {
			t.Helper()
			r.m.asksRoster("agentbot.roster", nil)(saidRoster(blocked))
			later(time.Second)
		}
		want := func(what string, kept bool) {
			t.Helper()
			if got := r.keptBack() != ""; got != kept {
				t.Errorf("%s: kept back %t", what, got)
			}
		}
		rules("/private", "/elsewhere")
		says(true)
		want("blocked", true)
		rules("/elsewhere")
		want("one is lifted, and the other may be the reason", true)
		says(false)
		want("its computer says that it is not", false)
		rules()
		rules("/elsewhere")
		want("the one that is ruled out, once more", false)
		rules("/private")
		want("the one that was lifted, once more", true)

		rules("/private", "/later")
		want("another one comes, and its computer has not said anything since", true)
		rules("/later")
		want("the later one is not the reason", false)
		rules("/private", "/later")
		says(true)
		rules()
		want("all are lifted", false)

		rules("/bots/helper", "/elsewhere")
		says(true)
		r.m.asksRoster("agentbot.roster", nil)(json.RawMessage(`{"running":true,"bots":[{"bot_id":"b1","name":"Helper","folder":"/bots/helper","blocked":true}]}`))
		later(time.Second)
		want("it lives in a blocked folder", true)
		rules("/elsewhere")
		want("the rule on that is lifted, and no other is the reason", false)
	})
}

// A roster counts for a block only when the computer went by the rules of now from the question to the answer. One that was asked for before
// another that is there already counts for nothing at all.
func TestARosterFromBeforeCountsForNothing(t *testing.T) {
	d := newTestDevices(t)
	d.opts.Store = newMemStore()
	m := offlineMachine(d, "mac", "Studio Mac")
	m.takeRows(botNode().sessions()) // b1 lives in /bots/helper, and its chat side is in /work/site
	ask := func() func(json.RawMessage) { return m.asksRoster("agentbot.roster", nil) }
	want := func(what, chats string) {
		t.Helper()
		if got := blockedNow(d, "mac"); got != chats {
			t.Errorf("%s: %s are blocked, want %s", what, got, chats)
		}
	}
	block(t, m, "/private")
	ask()(saidRoster(true))
	want("nobody knows which rules it goes by", "[]")
	told := m.tellsRules([]string{"/private"})
	ask()(saidRoster(true))
	want("it has not confirmed them", "[]")
	told(errors.New("timeout"))
	ask()(saidRoster(true))
	want("it may not have them", "[]")
	m.tellsRules(nil)(nil)
	ask()(saidRoster(true))
	want("they could not be read for it", "[]")
	first, second := m.tellsRules([]string{"/earlier"}), m.tellsRules([]string{"/private"})
	second(nil)
	first(nil)
	slow := ask()
	ask()(saidRoster(true))
	want("it goes by them", "[home side]")
	slow(saidRoster(false))
	want("a roster that was asked for earlier", "[home side]")
	told = m.tellsRules([]string{"/private"})
	ask()(saidRoster(false))
	want("it connects again, and may have come with others", "[home side]")
	told(nil)

	slow = ask()
	block(t, m, "/elsewhere")
	m.tellsRules([]string{"/elsewhere"})(nil)
	slow(saidRoster(true))
	want("the rules changed while it was asked", "[]")
	block(t, m, "/private")
	ask()(saidRoster(false))
	want("it still goes by the others, and rules nothing out", "[home side]")
	m.tellsRules([]string{"/private"})(nil)
	late := ask()
	ask()(saidRoster(false))
	late(json.RawMessage(`{"running":true,"bots":[{"bot_id":"b1","name":"Helper","folder":"/private","blocked":true}]}`))
	want("nor does an earlier one say where it lives", "[]")
}

// Invariant: what a computer said was blocked stays back while the bot has not moved and the rule on it stands, whatever that computer says after,
// loses, or runs instead. Once one that goes by the rules of now and knows where its bots live has said how they are, the known chats of each that
// is blocked there are kept back, whether or not it said where the bot lives. Those of any other are told, but for one that was last said to live in a folder which is blocked.
// Between two rosters, whatever is moved, lifted or added, whatever else the computer answers, and for the next manager, a chat is kept back
// exactly while there is a reason: a rule on the folder that its bot was last said to live in, or one that the computer went by when it said that
// the bot is blocked and that it has not ruled out since. Ordinary sessions are always told. All of that holds too when a manager cannot read at
// first what was kept, from when it can, and when the computer does not answer that it was told rules, and takes them up then, later or never: as long
// as it may, nothing that it says rules anything out.
func TestRapidWhatAComputerSaysOfABlockedBot(t *testing.T) {
	const site = "/work/site"
	places, bots := []string{"/a", "/b", "/c"}, []proto.BotID{"b1", "b2"}
	silent, kept, free, late, adrift := 0, 0, 0, 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		st := &unreadStore{memStore: newMemStore(), only: botChatsKey("")}
		type bot struct {
			at, said string   // where it lives, and where it was last said to
			open     bool     // its Home Chat is listed
			lost     bool     // while it is not, its computer does not know where the bot lives
			reasons  []string // the rules that the computer went by when it said that the bot is blocked, without those it ruled out
			word     []string // the rules of the last such word, as long as the bot has stayed since and was not found free
		}
		world := map[proto.BotID]*bot{"b1": {at: "/a"}, "b2": {at: "/b"}}
		var rules, there, by []string  // now, as the computer goes by them, and as it has confirmed them
		var lost [][]string            // those that it was told and did not answer, since it connected
		confirmed, old := false, false // it has said so to this manager, and it is an older one, which does not know blocked
		var m *Machine
		start := func() {
			d := newTestDevices(t)
			d.opts.Store = st
			m = offlineMachine(d, "mac", "Studio Mac")
		}
		edit := func() {
			rules = []string{}
			for _, place := range places {
				if rapid.Bool().Draw(rt, "blocks "+place) {
					rules = append(rules, place)
				}
			}
			blockAll(t, m, rules...)
		}
		answers := func() { // what was kept can be read from now on
			if st.unread.Swap(false) {
				m.botChats.mu.Lock()
				m.botChats.readAgain = time.Time{}
				m.botChats.mu.Unlock()
				late++
			}
		}
		start()
		for _, id := range bots {
			row := proto.Session{SessionID: string(id), Cwd: site}
			row.SetBot(&proto.BotRef{ID: id, Name: "Helper"})
			m.takeRows([]proto.Session{row, {SessionID: "plain", Cwd: site}})
		}
		for range rapid.IntRange(1, 30).Draw(rt, "steps") {
			what := rapid.SampledFrom([]string{"move", "rules", "confirm", "roster", "roster", "roster", "silence", "restart", "lose", "another program", "it can be read", "no answer", "it takes up lost rules"}).Draw(rt, "what")
			switch what {
			case "move":
				b := world[rapid.SampledFrom(bots).Draw(rt, "bot")]
				b.at, b.open, b.word = rapid.SampledFrom(places).Draw(rt, "to"), rapid.Bool().Draw(rt, "its Home Chat is listed"), nil
			case "lose": // it starts again, or finds the bots
				for _, id := range bots {
					world[id].lost = rapid.Bool().Draw(rt, "it loses "+string(id))
				}
			case "another program":
				old = !old
			case "rules":
				edit()
				if rapid.Bool().Draw(rt, "it is there") {
					there, by, confirmed = rules, rules, true
					m.tellsRules(rules)(nil)
				}
			case "no answer": // to one edit, and one to the next
				edit()
				m.tellsRules(rules)(errors.New("no answer"))
				lost = append(lost, rules)
				edit()
				there, by, confirmed = rules, rules, true
				m.tellsRules(rules)(nil)
			case "it takes up lost rules":
				if len(lost) > 0 {
					there = rapid.SampledFrom(lost).Draw(rt, "lost")
				}
			case "it can be read":
				answers()
			case "confirm": // it connects
				there, by, lost, confirmed = rules, rules, nil, true
				m.botChats.connects()
				m.tellsRules(append([]string{}, rules...))(nil)
			case "roster":
				roster := proto.OrcaBotRoster{Running: true, Bound: !old}
				for _, id := range bots {
					b := world[id]
					knows := b.open || !b.lost
					says := proto.OrcaBot{BotID: proto.OrcaRef(id), Name: "Helper", HomeSessionID: "orca-home"}
					if !old {
						says.Blocked = knows && slices.Contains(there, b.at)
						if says.Blocked || !knows && len(there) > 0 {
							says.HomeSessionID = proto.OrcaHomeWithheld
						}
					}
					if b.open {
						says.Folder, b.said = b.at, b.at
					}
					settled := !slices.ContainsFunc(lost, func(told []string) bool { return !slices.Equal(told, by) })
					switch sure := confirmed && slices.Equal(by, rules) && knows && !old; {
					case sure && !says.Blocked && !settled:
						adrift++
					case sure && !says.Blocked:
						b.reasons, b.word = slices.DeleteFunc(b.reasons, func(rule string) bool { return slices.Contains(rules, rule) }), nil
					case sure && b.open && slices.Contains(rules, b.at):
						b.reasons, b.word = nil, slices.Clone(rules)
					case sure:
						b.reasons, b.word = slices.Clone(rules), slices.Clone(rules)
					}
					roster.Bots = append(roster.Bots, says)
				}
				raw, _ := json.Marshal(roster)
				m.asksRoster("agentbot.roster", nil)(raw)
			case "silence":
				m.asksRoster("agentbot.roster", nil)(rapid.SampledFrom([]json.RawMessage{nil, json.RawMessage(`{"running":false,"bots":[]}`), json.RawMessage(`{"running":true,"bots":[]}`)}).Draw(rt, "instead"))
			case "restart":
				answers()
				m.knownBotChats(t.Context())
				writtenDown(rt, m)
				st.unread.Store(rapid.Bool().Draw(rt, "what was kept cannot be read"))
				start()
				lost, confirmed = nil, false
			}
			withheld := m.d.Withholds("mac")
			is := func(session string) bool {
				return withheld != nil && withheld(&proto.Session{SessionID: session, Cwd: site})
			}
			if is("plain") {
				rt.Fatal("an ordinary session is kept back")
			}
			if st.unread.Load() {
				continue // it goes by what was said since alone
			}
			for _, id := range bots {
				b, got := world[id], is(string(id))
				blocked, said := slices.Contains(rules, b.at), slices.Contains(rules, b.said)
				if slices.Contains(b.word, b.at) && blocked && !got {
					rt.Fatalf("after %s: %s was said to be blocked, has not moved and the rule on %s stands, and it is told", what, id, b.at)
				}
				if what == "roster" && confirmed && len(lost) == 0 && slices.Equal(there, rules) && !old && (b.open || !b.lost) {
					if got != (blocked || said) {
						rt.Fatalf("%s lives in %s, open %t, last said %q, rules %v: kept back %t", id, b.at, b.open, b.said, rules, got)
					}
					if blocked && !said {
						silent++
					}
				}
				if want := said || slices.ContainsFunc(b.reasons, func(rule string) bool { return slices.Contains(rules, rule) }); got != want {
					rt.Fatalf("after %s: %s, last said to live in %q, with %v as the reasons and the rules %v: kept back %t", what, id, b.said, b.reasons, rules, got)
				}
				if got {
					kept++
				} else {
					free++
				}
			}
		}
		answers()
		m.knownBotChats(t.Context())
		writtenDown(rt, m)
	})
	if silent == 0 || kept == 0 || free == 0 || late == 0 || adrift == 0 {
		t.Errorf("blocked without a folder %d times, kept back %d, told %d, read late %d, free as it may go by others %d", silent, kept, free, late, adrift)
	}
}
