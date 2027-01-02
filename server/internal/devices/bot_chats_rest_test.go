package devices

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// restNode is the computer of a manager that has an archive: what it was asked, how it answers, and what nobody is given of the archive.
type restNode struct {
	t       *testing.T
	d       *Devices
	m       *Machine
	node    *heldNode
	mu      sync.Mutex // guards the next three, which the node goes by
	asked   [][]string
	answer  func(sessions []wireids.SessionID) (proto.SessionsBots, error)
	bots    proto.OrcaBotRoster
	folders map[string]string    // of the archive's sessions
	changed map[string]time.Time // when their records changed
	of      int
}

// newRestNode is that computer, on store st, connected once up is closed. Its bot b1 lives in /bots/helper.
func newRestNode(t *testing.T, st Store, id string, up chan struct{}, folders map[string]string) *restNode {
	t.Helper()
	r := &restNode{t: t, d: newTestDevices(t), node: botNode(), folders: folders, changed: map[string]time.Time{}}
	r.d.opts.Store = st
	r.node.listed = []string{}
	for session := range folders {
		r.changed[session] = time.Now().Add(-time.Hour)
	}
	r.d.opts.ArchivedRow = func(machine, session string) (proto.Session, bool, bool) {
		folder, ok := folders[session]
		return proto.Session{SessionID: session, Cwd: folder}, ok, true
	}
	r.node.whose = func(sessions []wireids.SessionID) (proto.SessionsBots, error) {
		var ids []string
		for _, id := range sessions {
			ids = append(ids, id.String())
		}
		r.mu.Lock()
		r.asked = append(r.asked, ids)
		answer := r.answer
		r.mu.Unlock()
		if answer == nil {
			return proto.SessionsBots{}, nil
		}
		return answer(sessions)
	}
	r.node.says = map[string]any{"agentbot.roster": rosterOf{r}}
	r.m = laterMachine(t, r.d, id, id, r.node, up)
	return r
}

// rosterOf is what the node says of its bots as it is asked.
type rosterOf struct{ r *restNode }

func (o rosterOf) MarshalJSON() ([]byte, error) {
	o.r.mu.Lock()
	defer o.r.mu.Unlock()
	return json.Marshal(o.r.bots)
}

// learns has the archive told, as with every list of the computer's (fleetinventory.ArchivedBots).
func (r *restNode) learns() {
	r.d.LearnBotChats(r.m.cfg.ID, fmt.Sprint("archive ", r.of), func() ([]string, map[string]string, map[string]time.Time) {
		rest := maps.Clone(r.changed)
		maps.DeleteFunc(rest, func(session string, _ time.Time) bool { return r.folders[session] == "" })
		return nil, r.folders, rest
	})
}

// roster has the bots read by the door that the extensions' manager takes (CallNode). blocked: the bot's folder is, as the computer has it.
func (r *restNode) roster(blocked bool) {
	r.t.Helper()
	r.mu.Lock()
	r.bots = proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{{BotID: "b1", Name: "Helper", Folder: "/bots/helper", Blocked: blocked}}}
	r.mu.Unlock()
	if _, err := r.d.CallNode(r.t.Context(), r.m.cfg.ID, "agentbot.roster", nil); err != nil {
		r.t.Fatal(err)
	}
}

// says has the bots, or that Orca does not run, read by one of rosterDoors.
func (r *restNode) says(read func(r *restNode) error, running bool, bots ...proto.OrcaBot) {
	r.t.Helper()
	r.mu.Lock()
	r.bots = proto.OrcaBotRoster{Running: running, Bound: true, Bots: bots}
	r.mu.Unlock()
	if err := read(r); err != nil {
		r.t.Fatal(err)
	}
	later(time.Second)
}

// questions are what the computer was asked since the last call, a string for each.
func (r *restNode) questions() string {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []string
	for _, ids := range r.asked {
		slices.Sort(ids)
		all = append(all, strings.Join(ids, " "))
	}
	r.asked = nil
	return strings.Join(all, " | ")
}

// keptBack are the archive's sessions that nobody is given.
func (r *restNode) keptBack() string {
	var ids []string
	withheld := r.d.Withholds(r.m.cfg.ID)
	for session, folder := range r.folders {
		if withheld != nil && withheld(&proto.Session{SessionID: session, Cwd: folder}) {
			ids = append(ids, session)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, " ")
}

func (r *restNode) want(what, asked, keptBack string) {
	r.t.Helper()
	if got := r.questions(); got != asked {
		r.t.Errorf("%s: asked %q, want %q", what, got, asked)
	}
	if got := r.keptBack(); got != keptBack {
		r.t.Errorf("%s: %q are kept back, want %q", what, got, keptBack)
	}
}

func (r *restNode) answers(got proto.SessionsBots, err error) {
	r.answersBy(func([]wireids.SessionID) (proto.SessionsBots, error) { return got, err })
}

func (r *restNode) answersBy(answer func([]wireids.SessionID) (proto.SessionsBots, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

// botsChange has the node say that its bots changed.
func (r *restNode) botsChange() {
	r.node.mu.Lock()
	peer := r.node.peer
	r.node.mu.Unlock()
	_ = peer.Notify(proto.EventOrcaBotsChanged, map[string]any{})
}

// whoseTheyAre is what the computer knows: a chat of the blocked bot's in a folder no rule names, one of another bot's, one that is nobody's
// and one that is from its Orca without a word on whose it is. It has no word of the ordinary ones, whatever they are called.
var whoseTheyAre = proto.SessionsBots{Chats: []proto.SessionOfBot{{SessionID: "bots", Bot: proto.BotRef{ID: "b1", Name: "Helper"}, Folder: "/work/site", Home: "/bots/helper"},
	{SessionID: "other bot's", Bot: proto.BotRef{ID: "b2", Name: "Second"}, Folder: "/work/site", Home: "/bots/second"}},
	Nobodys: []wireids.SessionID{"nobodys"}, Unknown: []wireids.SessionID{"orcas"}}

func restFolders() map[string]string {
	return map[string]string{"bots": "/work/site", "other bot's": "/work/site", "nobodys": "/work/site", "orcas": "/work/site", "fork": "/work/site", "plain": "/work/helper"}
}

const allOfRest = "bots fork nobodys orcas other bot's plain"

// A chat of a blocked bot's that works where no rule holds is told from the rest of the archive by its computer alone. It is asked only while
// a bot is blocked there, once, and by the ids alone. Only the blocked bot's own is kept back, from the answer on: where a chat is from says
// nothing of whose it is, and no word of one nothing at all. The rule's lift gives it back, and what was learned holds for the next manager.
func TestTheRestOfTheArchiveIsAskedAboutWhileABotIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, up := newMemStore(), make(chan struct{})
		r, other := newRestNode(t, st, "mac", up, restFolders()), newRestNode(t, st, "win", up, restFolders())
		t.Cleanup(func() { later(time.Minute) })
		r.answers(whoseTheyAre, nil)
		all := []*restNode{r, other}
		for _, n := range all {
			block(t, n.m, "/bots/helper")
			n.learns()
			later(time.Minute)
			n.want("away", "", "")
		}
		close(up)
		later(time.Minute)
		for _, n := range all {
			n.learns()
			later(time.Minute)
			n.want("a folder is blocked, and nobody has said that a bot is", "", "")
			n.roster(true)
			later(time.Second)
		}
		r.want("its bot is", allOfRest, "bots")
		other.want("the same ids on another computer, which knows none", allOfRest, "")
		if params, _ := json.Marshal(proto.SessionsBotsRequest{Sessions: []wireids.SessionID{"bots"}}); string(params) != `{"sessions":["bots"]}` {
			t.Errorf("the computer is told more than the ids: %s", params)
		}
		block(t, r.m, "")
		r.want("lifted", "", "")
		block(t, r.m, "/bots/helper")
		r.want("blocked again: what is known holds at once", "", "bots")
		later(time.Second) // the store has it

		next := newRestNode(t, st, "mac", make(chan struct{}), restFolders())
		next.learns()
		next.want("the next manager, the computer away", "", "bots")
	})
}

// However often the computer connects or its bots change, it is not asked again about what it had no word of, for an hour. It is about what it
// knew, as a chat can be given to a bot, once a minute at most. A record that changes and another program of the computer's are asked about anew.
func TestTheRestOfTheArchiveIsNotAskedAboutOverAndOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, restFolders())
		t.Cleanup(func() { later(time.Minute) })
		r.answers(whoseTheyAre, nil)
		later(time.Second)
		block(t, r.m, "/bots/helper")
		r.learns()
		r.roster(true)
		later(time.Second)
		r.want("at first", allOfRest, "bots")
		changes := func(times int) {
			for range times {
				r.botsChange()
				later(3 * time.Second)
				r.learns()
				later(3 * time.Second)
			}
		}
		changes(5)
		r.want("its bots change within a minute", "", "bots")
		changes(10)
		r.want("and again", "nobodys orcas", "bots")
		later(2 * time.Minute)
		r.learns()
		later(time.Second)
		r.want("the last change, which came within that minute", "nobodys orcas", "bots")
		for range 20 {
			later(time.Minute)
			r.learns()
		}
		r.want("nothing changes", "", "bots")
		for range 3 {
			r.node.drop()
			later(time.Minute)
			r.learns()
			later(time.Second)
		}
		if got := r.questions(); strings.Contains(got, "plain") || strings.Contains(got, "fork") || strings.Count(got, "nobodys") > 3 {
			t.Errorf("it connects three times: asked %q", got)
		}

		given := whoseTheyAre
		given.Chats = append(slices.Clone(given.Chats), proto.SessionOfBot{SessionID: "nobodys", Bot: proto.BotRef{ID: "b1"}, Folder: "/work/site", Home: "/bots/helper"})
		given.Nobodys = nil
		r.answers(given, nil)
		later(time.Minute)
		changes(1)
		r.want("one is given to the bot", "nobodys orcas", "bots nobodys")

		r.answers(proto.SessionsBots{}, nil)
		later(time.Hour)
		r.learns()
		later(time.Second)
		if got := r.questions(); got != "fork orcas plain" && got != "fork plain" {
			t.Errorf("an hour later: asked %q", got)
		}
		if got := r.keptBack(); got != "bots nobodys" {
			t.Errorf("a book that has lost them takes nothing back: %q", got)
		}
		r.changed["plain"], r.of = time.Now(), r.of+1
		r.learns()
		later(time.Second)
		r.want("a record changes", "plain", "bots nobodys")
		r.m.mu.Lock()
		r.m.info.Version = "newer"
		r.m.mu.Unlock()
		later(time.Minute)
		r.learns()
		later(time.Second)
		r.want("another program", "fork orcas plain", "bots nobodys")
	})
}

// No answer is no answer: the sessions are asked about again, ever more seldom, and nothing is taken for ordinary or kept back meanwhile. The
// questions that cannot wait go on as before.
func TestTheRestOfTheArchiveWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, restFolders())
		t.Cleanup(func() { later(time.Minute) })
		r.answers(whoseTheyAre, errors.New("unknown method"))
		later(time.Second)
		block(t, r.m, "/bots/helper")
		r.learns()
		r.roster(true)
		tries := 0
		for range 24 * 60 {
			later(time.Minute)
			r.learns()
			if tries += strings.Count(r.questions(), "plain"); tries == 3 && r.keptBack() != "" {
				t.Fatalf("kept back without an answer: %s", r.keptBack())
			}
		}
		if tries < 24 || tries > 32 {
			t.Errorf("asked %d times in a day", tries)
		}
		r.node.drop()
		later(time.Second)
		r.learns()
		r.want("it connects again", "", "")
		r.answers(whoseTheyAre, nil)
		later(time.Hour)
		r.learns()
		later(time.Second)
		r.want("it answers", allOfRest, "bots")
	})
}

// The sessions of a blocked folder come first, and the rest of the archive goes on after them.
func TestTheRestOfTheArchiveWaitsForTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		folders := restFolders()
		folders["there"] = "/bots/helper/notes"
		r := newRestNode(t, newMemStore(), "mac", up, folders)
		t.Cleanup(func() { later(time.Minute) })
		later(time.Second)
		if _, err := r.m.editHiddenAgentDirs(t.Context(), func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) {
			return []proto.HiddenAgentDir{{Pattern: "/bots/helper", Enabled: true, Action: proto.AgentDirBlock}, {Pattern: "/bots/helper/*", Enabled: true, Action: proto.AgentDirBlock}}, nil
		}); err != nil {
			t.Fatal(err)
		}
		r.d.SetKeep(map[string][]string{"mac": {"plain"}})
		r.learns() // before the roster, which reads the book: what is listed would be asked about by itself then
		r.roster(true)
		later(10 * time.Second)
		r.want("one after the other", "plain there | bots fork nobodys orcas other bot's", "")
		r.answers(proto.SessionsBots{}, errors.New("busy"))
		r.botsChange()
		later(65 * time.Second)
		if got := r.questions(); got != "plain there | plain there | plain there" {
			t.Errorf("those that cannot wait are asked about again as before: %q", got)
		}
	})
}

// Only a bot that is blocked opens the questions: by the computer's own word, or by the rules of now and where its bots live. That Orca does
// not run says nothing, so what was known of its bots stands.
func TestWhatOpensTheQuestionsAboutTheRest(t *testing.T) {
	d := newTestDevices(t)
	d.opts.Store = newMemStore()
	m := offlineMachine(d, "mac", "Studio Mac")
	roster := func(running bool, bots ...proto.OrcaBot) {
		raw, _ := json.Marshal(proto.OrcaBotRoster{Running: running, Bots: bots})
		m.asksRoster("agentbot.roster", nil)(raw)
	}
	want := func(what string, is bool) {
		t.Helper()
		if got := m.hasBlockedBot(t.Context()); got != is {
			t.Errorf("%s: %t", what, got)
		}
	}
	roster(true, proto.OrcaBot{BotID: "b1", Folder: "/bots/helper", Blocked: true})
	want("no rule", false)
	block(t, m, "/work/site")
	want("the computer has it as blocked, by a link that is not known here", true)
	roster(true, proto.OrcaBot{BotID: "b1", Folder: "/bots/helper"}, proto.OrcaBot{BotID: "b2"})
	want("another folder is", false)
	block(t, m, "/bots/helper")
	want("its folder is", true)
	roster(false)
	want("Orca does not run", true)
	roster(true)
	want("it has no bots any more", false)
	m.takeRows(botNode().sessions())
	want("its Home Chat was listed there once", true)
	m.asksRoster("agentbot.roster", nil)(json.RawMessage(`"not a roster"`))
	want("an answer that cannot be read", true)
	m.asksRoster("agentbot.describe", nil)(json.RawMessage(`{"running":true}`))
	want("another answer", true)
	block(t, m, "")
	want("lifted", false)
}

// rosterDoors are the two that a roster is asked for by: the manager's own, which the extensions' manager takes, and the hub's.
var rosterDoors = map[string]func(r *restNode) error{
	"the manager's": func(r *restNode) error {
		_, err := r.d.CallNode(r.t.Context(), r.m.cfg.ID, "agentbot.roster", nil)
		return err
	},
	"the hub's": func(r *restNode) error {
		_, err := r.d.Call(r.t.Context(), devicewire.NodeCall{MachineID: r.m.cfg.ID, Method: "agentbot.roster", TimeoutMS: 2000})
		return err
	},
}

// A roster counts by whichever door it was asked for.
func TestARosterCountsByEitherDoor(t *testing.T) {
	for door, read := range rosterDoors {
		synctest.Test(t, func(t *testing.T) {
			up := make(chan struct{})
			close(up)
			r := newRestNode(t, newMemStore(), "mac", up, restFolders())
			t.Cleanup(func() { later(time.Minute) })
			r.answers(whoseTheyAre, nil)
			later(time.Second)
			block(t, r.m, "/bots/helper")
			r.learns()
			if err := read(r); err != nil { // Orca does not run there
				t.Fatal(door, err)
			}
			later(time.Second)
			r.want(door+" door, Orca does not run", "", "")
			r.mu.Lock()
			r.bots = proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{{BotID: "b1", Folder: "/bots/helper", Blocked: true}}}
			r.mu.Unlock()
			if err := read(r); err != nil {
				t.Fatal(door, err)
			}
			later(time.Second)
			r.want(door+" door", allOfRest, "bots")
			if err := read(r); err != nil {
				t.Fatal(door, err)
			}
			later(time.Minute)
			r.want(door+" door, the same roster again", "", "bots")
		})
	}
}

// A bot that moves into a blocked folder takes the chats along that are known to be its, and they are back when it moves out or the rule is
// lifted. Only the roster says that it moved: no list has its Home Chat any more, and nobody asks about a chat whose owner is known. It holds
// for that bot by its id, on that computer, also once the computer is away and for the next manager. No other word takes it back: not that
// Orca does not run, not a roster without the bot, and not one that does not say where it lives. The apps are told of a move, and not of the
// same roster again nor while there is no rule.
func TestABotThatMovesTakesItsKnownChatsAlong(t *testing.T) {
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
			says := func(n *restNode, running bool, bots ...proto.OrcaBot) { t.Helper(); n.says(read, running, bots...) }
			lives := func(folder string, blocked bool) []proto.OrcaBot {
				home := proto.OrcaRef("orca-home")
				if blocked {
					home = proto.OrcaHomeWithheld
				}
				return []proto.OrcaBot{{BotID: "b1", Name: "Helper", Folder: folder, Blocked: blocked, HomeSessionID: home}, {BotID: "b2", Name: "Helper", Folder: "/bots/second"}}
			}
			for _, n := range []*restNode{r, other} { // the lists have the chats, and the old home
				block(t, n.m, "/bots/new")
				n.m.takeRows([]proto.Session{chat("bots", "b1", "/work/site", false), chat("earlier home", "b1", "/bots/old", true), chat("namesake's", "b2", "/work/site", false)})
				n.learns()
				says(n, true, lives("/bots/old", false)...)
				n.want(door+" door: it lives where no rule holds", "", "")
			}
			const its = "bots earlier home"
			told.Store(0)
			says(r, true, lives("/bots/new", true)...)
			r.want(door+" door: it moves into a blocked folder", "plain", its)
			says(r, true, lives("/bots/new", true)...)
			r.want(door+" door: the same roster again", "", its)
			if got := told.Load(); got != 1 {
				t.Errorf("%s door: the apps are told %d times of one move", door, got)
			}
			says(r, false)
			r.want(door+" door: Orca does not run", "", its)
			says(r, true)
			r.want(door+" door: it is not in the roster", "", its)
			says(r, true, lives("", true)...)
			r.want(door+" door: nobody says where it lives", "", its)
			next := newRestNode(t, st, "mac", make(chan struct{}), folders()) // before a list has the book written for another reason
			next.learns()
			next.want(door+" door: the next manager, the computer away", "", its)
			r.node.drop()
			later(time.Minute)
			r.learns()
			later(time.Second)
			r.want(door+" door: the computer connects again", "", its)
			other.want(door+" door: the same ids on another computer, where it has not moved", "", "")

			says(r, true, lives("/bots/third", false)...)
			r.want(door+" door: it moves out", "", "")
			says(r, true, lives("/bots/new", true)...)
			r.want(door+" door: and in again", "", its)
			block(t, r.m, "")
			r.want(door+" door: lifted", "", "")
			told.Store(0)
			says(r, true, lives("/bots/third", false)...)
			if got := told.Load(); got != 0 {
				t.Errorf("%s door: the apps are told %d times of a move while no rule blocks", door, got)
			}
			if sent := r.node.sent(); len(sent) != 0 {
				t.Errorf("%s door: sent %v", door, sent)
			}
		})
	}
}

// The computer's book can have an older home of a bot's than its roster, and says it with the answer about another chat. The next roster sets
// that right, though it is the same as the last one.
func TestTheNextRosterSetsAnOlderHomeRight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, map[string]string{"bots": "/work/site", "plain": "/work/site"})
		t.Cleanup(func() { later(time.Minute) })
		r.answers(proto.SessionsBots{Chats: []proto.SessionOfBot{{SessionID: "bots", Bot: proto.BotRef{ID: "b1", Name: "Helper"}, Folder: "/work/site", Home: "/bots/old"}}}, nil)
		later(time.Second)
		block(t, r.m, "/bots/helper")
		r.learns()
		r.roster(true)
		later(time.Second)
		if got := r.questions(); got != "bots plain" {
			t.Fatalf("asked %q", got)
		}
		r.roster(true)
		later(time.Second)
		r.want("the same roster again", "", "bots")
	})
}

// The first roster counts for the chats that the manager before this one knew, also when nobody has looked at those yet.
func TestTheFirstRosterCountsForWhatWasKnownBefore(t *testing.T) {
	d, st := newTestDevices(t), newMemStore()
	st.kv[botChatsKey("mac")] = json.RawMessage(`{"chats":{"bots":{"bot":{"id":"b1","name":"Helper"},"folder":"/work/site","seen":"2026-12-01T00:00:00Z"}},"homes":{"b1":"/bots/old"}}`)
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	raw, _ := json.Marshal(proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{{BotID: "b1", Folder: "/bots/new"}}})
	m.asksRoster("agentbot.roster", nil)(raw)
	block(t, m, "/bots/new")
	if got := blockedNow(d, "mac"); got != "[bots]" {
		t.Errorf("its bot moved: %s are blocked", got)
	}
	block(t, m, "/bots/old")
	if got := blockedNow(d, "mac"); got != "[]" {
		t.Errorf("where it lived before: %s are blocked", got)
	}
}

// Of a bot that is gone the computer may still have the chats, and not where it lived. What is known here of that holds. When nothing is, nobody
// can say that it was blocked: its chats are told, and asked about as seldom as those that the computer has no word of.
func TestTheRestOfTheArchiveOfABotThatIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, map[string]string{"old": "/work/site", "older": "/work/site"})
		t.Cleanup(func() { later(time.Minute) })
		r.answers(proto.SessionsBots{Chats: []proto.SessionOfBot{{SessionID: "old", Bot: proto.BotRef{ID: "b1"}, Folder: "/work/site"}, {SessionID: "older", Bot: proto.BotRef{ID: "gone"}, Folder: "/work/site"}}}, nil)
		later(time.Second)
		block(t, r.m, "/bots/helper")
		r.m.takeRows(botNode().sessions()) // b1's Home Chat was in a list
		r.roster(true)
		r.learns()
		later(time.Second)
		r.want("one of them is known to have lived there", "old older", "old")
		for range 10 {
			r.botsChange()
			later(2 * time.Minute)
			r.learns()
		}
		r.want("the bots change", "", "old")
	})
}

// A computer that does not come to an end with the rest keeps nothing else waiting for long.
func TestASlowAnswerAboutTheRestHoldsNothingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, restFolders())
		t.Cleanup(func() { later(time.Minute) })
		var urgent sync.Map
		r.answersBy(func(sessions []wireids.SessionID) (proto.SessionsBots, error) {
			if slices.Contains(sessions, "kept") {
				urgent.LoadOrStore("kept", time.Now())
				return proto.SessionsBots{}, nil
			}
			later(40 * time.Second)
			return whoseTheyAre, nil
		})
		later(time.Second)
		block(t, r.m, "/bots/helper")
		r.learns()
		began := time.Now()
		r.roster(true)
		later(time.Second)
		r.d.SetKeep(map[string][]string{"mac": {"kept"}})
		r.botsChange()
		later(45 * time.Second)
		if at, asked := urgent.Load("kept"); !asked || at.(time.Time).Sub(began) > restWait+botChatsPause {
			t.Errorf("asked %t, at %v", asked, at)
		}
		if got := r.keptBack(); got != "" {
			t.Errorf("an answer that nobody waits for any more counts: %s", got)
		}
	})
}

// A record that has no folder either may be of a chat in a blocked one, so the computer is asked about it as soon as any rule there blocks,
// whether or not a bot is known to be blocked, and with the ones that cannot wait. Only its word that the session is from Orca, or a blocked
// bot's, keeps it back. That the folder is not known, an ordinary session and one that it has no word of do not, nor does its word on a
// session in a folder that no rule blocks. The lift gives all back and sends nothing.
func TestARecordWithoutAFolderIsAskedAboutToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, up := newMemStore(), make(chan struct{})
		folders := func() map[string]string {
			return map[string]string{"lost": "", "nobodys": "", "ordinary": "", "site": "/work/site"}
		}
		r, other := newRestNode(t, st, "mac", up, folders()), newRestNode(t, st, "win", up, folders())
		t.Cleanup(func() { later(time.Minute) })
		r.answers(proto.SessionsBots{Nobodys: []wireids.SessionID{"nobodys"}, Unknown: []wireids.SessionID{"lost", "site"}}, nil)
		for _, n := range []*restNode{r, other} {
			n.learns()
			n.want("no rule", "", "")
			block(t, n.m, "/bots/helper")
			n.learns()
			later(time.Second)
			n.want("away", "", "")
		}
		close(up)
		later(time.Minute)
		for _, n := range []*restNode{r, other} {
			n.learns()
			later(10 * time.Second)
		}
		const nowhere = "lost nobodys ordinary"
		r.want("a rule blocks, and no bot is known to be blocked", nowhere, "lost")
		other.want("the same ids on another computer, which knows none", nowhere, "")
		r.roster(true)
		later(10 * time.Second)
		r.want("a bot is blocked: the known folder is asked about apart, and is not a blocked one", "site", "lost")

		r.node.drop()
		later(5 * time.Minute)
		r.learns()
		later(10 * time.Second)
		if got := r.questions(); !strings.HasPrefix(got, nowhere) || strings.Count(got, "ordinary") != 1 || r.keptBack() != "lost" {
			t.Errorf("it connects again: asked %q, %q are kept back", got, r.keptBack())
		}
		r.answers(proto.SessionsBots{Chats: []proto.SessionOfBot{{SessionID: "ordinary", Bot: proto.BotRef{ID: "b1"}, Folder: "/work/site", Home: "/bots/helper"}}, Nobodys: []wireids.SessionID{"nobodys"}}, nil)
		r.botsChange()
		later(10 * time.Second)
		if got := r.keptBack(); got != "lost ordinary" {
			t.Errorf("one is given to the blocked bot, and there is no word of another any more: %q are kept back", got)
		}

		next := newRestNode(t, st, "mac", make(chan struct{}), folders())
		next.learns()
		next.want("the next manager, the computer away", "", "lost ordinary")
		r.questions()
		block(t, r.m, "")
		r.learns()
		later(time.Minute)
		r.want("lifted", "", "")
		if sent := r.node.sent(); len(sent) != 0 {
			t.Errorf("sent %v", sent)
		}
		block(t, r.m, "/bots/helper")
		if got := r.keptBack(); got != "lost ordinary" {
			t.Errorf("blocked again: %q are kept back", got)
		}
	})
}

// Without an answer, or with one from before the computer could say it, nothing is known of a record that has no folder. It is told, and asked
// about again as any that cannot wait.
func TestARecordWithoutAFolderAndWithoutAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := make(chan struct{})
		close(up)
		r := newRestNode(t, newMemStore(), "mac", up, map[string]string{"lost": "", "ordinary": ""})
		t.Cleanup(func() { later(time.Minute) })
		r.answers(proto.SessionsBots{}, errors.New("unknown method"))
		later(time.Second)
		block(t, r.m, "/bots/helper")
		r.learns()
		later(botChatsAgain * 5 / 2)
		r.want("it fails", "lost ordinary | lost ordinary | lost ordinary", "")
		r.answers(proto.SessionsBots{}, nil)
		later(botChatsAgain)
		r.want("an older one has no word for it", "lost ordinary", "")
		r.answers(proto.SessionsBots{Unknown: []wireids.SessionID{"lost"}}, nil)
		r.botsChange()
		later(10 * time.Second)
		r.want("it is updated, and says so", "lost ordinary", "lost")
	})
}

// A large archive goes in batches with a pause between them, those whose record changed last first, and once in an hour.
func TestTheRestOfALargeArchive(t *testing.T) {
	for _, n := range []int{5000, restMost + 1234} {
		synctest.Test(t, func(t *testing.T) {
			folders := make(map[string]string, n)
			for i := range n {
				folders[fmt.Sprintf("00000000-0000-4000-8000-%012d", i)] = fmt.Sprintf("/work/p%d", i%200)
			}
			up := make(chan struct{})
			close(up)
			r := newRestNode(t, newMemStore(), "mac", up, folders)
			t.Cleanup(func() { later(time.Minute) })
			base := time.Now().Add(-30 * 24 * time.Hour)
			for i := range n {
				r.changed[fmt.Sprintf("00000000-0000-4000-8000-%012d", i)] = base.Add(time.Duration(i) * time.Second)
			}
			later(time.Second)
			block(t, r.m, "/bots/helper")
			r.learns()
			began, bytes, sessions, last, first := time.Now(), 0, 0, time.Duration(0), ""
			r.answersBy(func(ids []wireids.SessionID) (proto.SessionsBots, error) {
				r.mu.Lock()
				defer r.mu.Unlock()
				raw, _ := json.Marshal(proto.SessionsBotsRequest{Sessions: ids})
				if first == "" {
					first = ids[0].String()
				}
				if len(ids) > restBatch {
					t.Errorf("%d at once", len(ids))
				}
				bytes, sessions, last = bytes+len(raw), sessions+len(ids), time.Since(began)
				return proto.SessionsBots{}, nil
			})
			r.roster(true)
			for range 50 {
				later(time.Minute)
				r.botsChange()
				r.learns()
			}
			synctest.Wait()
			r.mu.Lock()
			defer r.mu.Unlock()
			t.Logf("%d records: %d ids in %d questions, %d KB, the last after %v", n, sessions, len(r.asked), bytes/1000, last)
			if want := min(n, restMost); sessions != want || len(r.asked) != (want+restBatch-1)/restBatch || last > time.Duration(want/restBatch)*botChatsPause || first != fmt.Sprintf("00000000-0000-4000-8000-%012d", n-1) {
				t.Errorf("asked about %d, want %d; the first is %s", sessions, want, first)
			}
		})
	}
}
