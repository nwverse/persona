package devices_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// archiveNode is a computer with a bot, over a connection of its own: what it says of its bots and of whose chats sessions are, and what it
// was asked. With lives set its roster is the one that a computer makes: its bot is blocked when one of the rules that it was told blocks that
// folder, and the folder is said while the bot's Home Chat is listed (open). While it is not, one that lost the bot does not know where it
// lives, and says neither that it is blocked nor which its Home Chat is. An older one never knows of a bot that it is blocked. With link set the
// bot's folder is that link to lives, which the computer follows.
type archiveNode struct {
	mu      sync.Mutex
	roster  proto.OrcaBotRoster
	lives   string
	link    string
	open    bool
	lost    bool
	older   bool
	rules   []string
	told    int // how often it was told rules
	listed  []proto.Session
	away    bool
	refuses bool // it does not give its roster
	rosters int
	whose   proto.SessionsBots
	asked   []string
	peer    *rpc.Peer
}

// says is its roster. n.mu is held.
func (n *archiveNode) says() proto.OrcaBotRoster {
	if n.lives == "" {
		return n.roster
	}
	bot, lost := proto.OrcaBot{BotID: "bot-1", Name: "Helper", Agent: "claude", HomeSessionID: "orca-home"}, n.lost && !n.open
	if n.open {
		bot.Folder = cmp.Or(n.link, n.lives)
	}
	if n.older {
		return proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{bot}}
	}
	bot.Blocked = !lost && proto.DirPatternMatchedOn(n.lives, "/home/example", "", n.rules) != ""
	if bot.Blocked || lost && len(n.rules) > 0 {
		bot.HomeSessionID = proto.OrcaHomeWithheld
	}
	return proto.OrcaBotRoster{Running: true, Bound: true, Bots: []proto.OrcaBot{bot}}
}

func (n *archiveNode) dial(context.Context) (net.Conn, error) {
	n.mu.Lock()
	away := n.away
	n.mu.Unlock()
	if away {
		return nil, errors.New("it is away")
	}
	ours, its := net.Pipe()
	p := rpc.New("node", its)
	p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		switch method {
		case "node.info":
			return proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Home: "/home/example", Version: "test", Protocol: nodeproto.Version,
				Capabilities: []string{nodeproto.Sessions, nodeproto.OrcaBots}}, nil
		case "node.configure":
			var told struct {
				Rules *[]string `json:"agent_dirs_blocked"`
			}
			if json.Unmarshal(params, &told) == nil && told.Rules != nil {
				n.rules = *told.Rules
				n.told++
			}
			return map[string]any{}, nil
		case "sessions.list":
			return map[string]any{"sessions": append([]proto.Session{}, n.listed...)}, nil
		case "agentbot.roster":
			if n.rosters++; n.refuses {
				return nil, &rpc.Error{Code: "unavailable", Message: "bots are unavailable"}
			}
			return n.says(), nil
		case proto.MethodSessionsBots:
			var req proto.SessionsBotsRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			for _, id := range req.Sessions {
				n.asked = append(n.asked, id.String())
			}
			return n.whose, nil
		}
		return map[string]any{}, nil
	}
	n.mu.Lock()
	n.peer = p
	n.mu.Unlock()
	go func() { _ = p.Serve(context.Background(), its); _ = its.Close() }()
	return ours, nil
}

func (n *archiveNode) set(change func(n *archiveNode)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	change(n)
}

// changes has the computer say that its bots changed.
func (n *archiveNode) changes() {
	n.mu.Lock()
	peer := n.peer
	n.mu.Unlock()
	_ = peer.Notify(proto.EventOrcaBotsChanged, map[string]any{})
}

// goesBy: the computer was told that folders are blocked, and no others.
func (n *archiveNode) goesBy(folders ...string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Equal(n.rules, folders)
}

// questions are the sessions that the computer was asked about, in order, and how often its roster was read.
func (n *archiveNode) questions() (string, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	asked := slices.Clone(n.asked)
	slices.Sort(asked)
	return strings.Join(asked, " "), n.rosters
}

// archiveSettings is what the devices keep.
type archiveSettings struct {
	mu   sync.Mutex
	kept map[string]json.RawMessage
	slow map[string]func() // what the next read of a key does first
	read map[string]int    // how often a key was asked for
}

// holds has the next read of key wait for goOn. It says waits once it does.
func (s *archiveSettings) holds(t *testing.T, key string) (waits <-chan struct{}, goOn func()) {
	is, on := make(chan struct{}), make(chan struct{})
	goOn = sync.OnceFunc(func() { close(on) })
	t.Cleanup(goOn)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slow = map[string]func(){key: func() { close(is); <-on }}
	return is, goOn
}

func (s *archiveSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	slow := s.slow[key]
	delete(s.slow, key)
	if s.read == nil {
		s.read = map[string]int{}
	}
	s.read[key]++
	s.mu.Unlock()
	if slow != nil {
		slow()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.kept[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *archiveSettings) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept[key] = raw
	return err
}

// has: what is kept under key has words in it.
func (s *archiveSettings) has(key, words string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(string(s.kept[key]), words)
}

func (s *archiveSettings) TakeSetting(context.Context, string, any) (bool, error) { return false, nil }

// until waits for ok, which is asked again and again.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick, over := time.NewTicker(20*time.Millisecond), time.After(30*time.Second)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-over:
			t.Fatal("waited in vain: " + what)
		}
	}
}

// archiveManager is a manager with an archive, whose sessions worked in folders: real devices and the real extensions' manager, over nodes.
func archiveManager(t *testing.T, store *archiveSettings, nodes map[string]*archiveNode, folders map[string]string) (d *devices.Devices, stop func()) {
	t.Helper()
	var h *extmgr.Manager
	d = devices.New(devices.Options{Store: store, Hub: quietHub{},
		DialNode:               func(machine string) func(context.Context) (net.Conn, error) { return nodes[machine].dial },
		OnEvent:                func(machine, event string, params json.RawMessage) bool { return h.NodeEvent(machine, event, params) }, // as managerhost has it
		HiddenAgentDirsChanged: func(machine string) { h.NodeEvent(machine, proto.EventOrcaBotsChanged, nil) },                          // and this
		ArchivedRow: func(_, session string) (proto.Session, bool, bool) {
			folder, ok := folders[session]
			return proto.Session{SessionID: session, Cwd: folder}, ok, true
		}})
	h = extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Devices: d, BlocksAgentFolder: d.BlocksAgentFolder})
	var machines []json.RawMessage
	for id := range nodes {
		raw, _ := json.Marshal(devices.MachineConfig{ID: id, Name: id, Kind: "local"})
		machines = append(machines, raw)
	}
	d.Configure(devicewire.Config{Machines: machines})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	stop = func() { cancel(); running.Wait() }
	t.Cleanup(stop)
	running.Go(func() { _ = h.Run(ctx) })
	<-h.Started()
	running.Go(func() { _ = d.Run(ctx) })
	return d, stop
}

// The roster that the extensions' manager reads by itself, every half minute and when a computer says that its bots changed, is what has a
// blocked bot's chat found in the rest of the archive. Both are the real ones here, and only the computers are made up. Nothing was known of
// the bot before: no list had its Home Chat and nothing is kept of where it lives. Until the roster is there nothing is asked. Only the
// blocked bot's own chat is kept back then, on its own computer, and a roster that is read again, or refused, asks nothing again and takes
// nothing back. The same roster says that the bot moved out of the blocked folder, and back into it, and the known chats go by that, also after
// an answer from a book with an older home. Here and not in extmgr, as the benchmark of both is.
func TestTheRosterThatTheManagerReadsFindsABlockedBotsChat(t *testing.T) {
	rules, _ := json.Marshal([]proto.HiddenAgentDir{{Pattern: "/home/example/.orca/bots/helper", Enabled: true, Action: proto.AgentDirBlock}})
	store := &archiveSettings{kept: map[string]json.RawMessage{"agent_dirs_hidden/machine-b": rules, "agent_dirs_hidden/machine-c": rules}}
	blocked := proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{{BotID: "bot-1", Name: "Helper", Agent: "claude", HomeSessionID: proto.OrcaHomeWithheld,
		Folder: "/home/example/.orca/bots/helper", Blocked: true}}}
	nodes := map[string]*archiveNode{"machine-b": {refuses: true, roster: blocked, whose: proto.SessionsBots{Chats: []proto.SessionOfBot{
		{SessionID: "bots", Bot: proto.BotRef{ID: "bot-1", Name: "Helper"}, Folder: "/work/site", Home: "/home/example/.orca/bots/helper"}}}},
		"machine-c": {roster: blocked}} // it has the bot too, and no word of these sessions
	folders := map[string]string{"bots": "/work/site", "plain": "/work/site", "late": "/work/site"}
	d, _ := archiveManager(t, store, nodes, folders)

	changed := map[string]time.Time{"bots": time.Now().Add(-time.Hour), "plain": time.Now().Add(-time.Hour)}
	learns := func() { // as every list that is told does (fleetinventory.ArchivedBots)
		for id := range nodes {
			d.LearnBotChats(id, &changed, func() ([]string, map[string]string, map[string]time.Time) { return nil, folders, changed })
		}
	}
	told := func(machine, session string) bool {
		withheld := d.Withholds(machine)
		return withheld == nil || !withheld(&proto.Session{SessionID: session, Cwd: folders[session]})
	}
	b, c := nodes["machine-b"], nodes["machine-c"]
	until(t, "the other computer's roster is read and it is asked", func() bool { learns(); asked, _ := c.questions(); return asked == "bots plain" })
	until(t, "this one refuses its roster", func() bool { _, rosters := b.questions(); return rosters > 0 })
	learns()
	if asked, _ := b.questions(); asked != "" || !told("machine-b", "bots") {
		t.Errorf("without a roster: asked about %q, the bot's chat is told: %t", asked, told("machine-b", "bots"))
	}

	b.set(func(n *archiveNode) { n.refuses = false })
	b.changes()
	until(t, "its computer says whose the chat is", func() bool { return !told("machine-b", "bots") })
	if asked, _ := b.questions(); asked != "bots plain" || !told("machine-b", "plain") || !told("machine-c", "bots") || !told("machine-c", "plain") {
		t.Errorf("asked about %q; told: the ordinary one %t, and on the other computer %t %t", asked, told("machine-b", "plain"), told("machine-c", "bots"), told("machine-c", "plain"))
	}

	// The bots change, also without an answer. What comes after that is asked about, and nothing before it again.
	for i := range 4 {
		b.set(func(n *archiveNode) { n.refuses = i%2 == 1 })
		_, before := b.questions()
		b.changes()
		until(t, "its roster is read again", func() bool { _, rosters := b.questions(); return rosters > before })
	}
	next := map[string]time.Time{"bots": changed["bots"], "plain": changed["plain"], "after": time.Now()}
	until(t, "a later record is asked about", func() bool {
		d.LearnBotChats("machine-b", &next, func() ([]string, map[string]string, map[string]time.Time) {
			return nil, map[string]string{"bots": "/work/site", "plain": "/work/site", "after": "/work/site"}, next
		})
		asked, _ := b.questions()
		return strings.Contains(asked, "after")
	})
	if asked, _ := b.questions(); asked != "after bots plain" || told("machine-b", "bots") || !told("machine-b", "plain") {
		t.Errorf("asked about %q in all; told: the bot's %t, the ordinary one %t", asked, told("machine-b", "bots"), told("machine-b", "plain"))
	}

	lives := func(folder string, blocked bool) {
		b.set(func(n *archiveNode) {
			n.refuses, n.roster = false, proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{{BotID: "bot-1", Name: "Helper", Agent: "claude", Folder: folder, Blocked: blocked}}}
		})
		b.changes()
	}
	lives("/home/example/.orca/bots/elsewhere", false)
	until(t, "the bot moved out of the blocked folder", func() bool { return told("machine-b", "bots") })
	lives("/home/example/.orca/bots/helper", true)
	until(t, "it moved back", func() bool { return !told("machine-b", "bots") })
	b.set(func(n *archiveNode) { n.refuses = true })
	for range 2 { // the second is read once the first refusal has been dealt with
		_, before := b.questions()
		b.changes()
		until(t, "its roster is refused", func() bool { _, rosters := b.questions(); return rosters > before })
	}
	if asked, _ := b.questions(); asked != "after bots plain" || told("machine-b", "bots") || !told("machine-b", "plain") || !told("machine-c", "bots") {
		t.Errorf("it moved: asked about %q in all; told: its chat %t, the ordinary one %t, the same id on the other computer %t", asked,
			told("machine-b", "bots"), told("machine-b", "plain"), told("machine-c", "bots"))
	}

	// The computer's book still has the older home when it is asked about another chat. The apps are told of what was learned, which has the
	// roster read again: that sets it right, long before the next look, and ends there.
	b.set(func(n *archiveNode) {
		n.refuses = false
		n.whose.Chats = append(slices.Clone(n.whose.Chats), proto.SessionOfBot{SessionID: "late", Bot: proto.BotRef{ID: "bot-1", Name: "Helper"}, Folder: "/work/site", Home: "/home/example/.orca/bots/elsewhere"})
	})
	last, began := maps.Clone(next), time.Now()
	last["late"] = began
	until(t, "the chat with the older home is asked about and kept back, and so is the other", func() bool {
		d.LearnBotChats("machine-b", &last, func() ([]string, map[string]string, map[string]time.Time) { return nil, folders, last })
		return !told("machine-b", "late") && !told("machine-b", "bots")
	})
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("only the next look at the roster set it right, after %v", took)
	}
	if _, rosters := b.questions(); rosters > 40 || !told("machine-b", "plain") {
		t.Errorf("its roster was read %d times in all; the ordinary one is told: %t", rosters, told("machine-b", "plain"))
	}
}

// blocking are rules that block folders.
func blocking(folders ...string) (rules []proto.HiddenAgentDir) {
	for _, folder := range folders {
		rules = append(rules, proto.HiddenAgentDir{Pattern: folder, Enabled: true, Action: proto.AgentDirBlock})
	}
	return rules
}

// helpersChats is the list of a computer whose bot lives in home: its Home Chat, a chat of it elsewhere and an ordinary session.
func helpersChats(home string) []proto.Session {
	chat := func(session, folder string, home bool) proto.Session {
		s := proto.Session{SessionID: session, Cwd: folder}
		s.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Home: home})
		return s
	}
	return []proto.Session{chat("home", home, true), chat("side", "/work/site", false), {SessionID: "plain", Cwd: "/work/site"}}
}

// keptBackOf are the sessions of machine that nobody is given, of those in folders.
func keptBackOf(d *devices.Devices, machine string, folders map[string]string) string {
	withheld, ids := d.Withholds(machine), []string{}
	for session, folder := range folders {
		if withheld != nil && withheld(&proto.Session{SessionID: session, Cwd: folder}) {
			ids = append(ids, session)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, " ")
}

// A bot moves into a blocked folder while its Home Chat is not listed. Its computer says then that it is blocked, and not where it lives. The real
// extensions' manager hears that by itself, and the bot's known chats are kept back, on that computer alone. They go by what the computer says,
// and so by the rules that it was told: they are back when the rule on the bot is lifted, though another one stands, and when the bot moves out.
// While the computer is away any rule of then may be the reason, for the next manager too, and a later one is not. Once it is here again it says.
func TestAManagerHearsThatABotIsBlockedAndNotWhereItLives(t *testing.T) {
	const old, private, elsewhere = "/home/example/.orca/bots/helper", "/home/example/private/*", "/srv/elsewhere"
	raw, _ := json.Marshal(blocking(private, elsewhere))
	store := &archiveSettings{kept: map[string]json.RawMessage{"agent_dirs_hidden/machine-b": raw, "agent_dirs_hidden/machine-c": raw}}
	listed := helpersChats(old)
	nodes := map[string]*archiveNode{"machine-b": {lives: old, open: true, listed: listed}, "machine-c": {lives: old, open: true, listed: listed}}
	folders := map[string]string{"home": old, "side": "/work/site", "plain": "/work/site"}
	d, stop := archiveManager(t, store, nodes, folders)
	kept := func(d *devices.Devices, machine string) string { return keptBackOf(d, machine, folders) }
	const its = "home side"
	rules := func(d *devices.Devices, patterns ...string) {
		t.Helper()
		if _, err := d.EditHiddenAgentDirs(t.Context(), "machine-b", func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return blocking(patterns...), nil }); err != nil {
			t.Fatal(err)
		}
	}
	b := nodes["machine-b"]
	moves := func(to string) { b.set(func(n *archiveNode) { n.lives, n.open = to, false }); b.changes() }
	until(t, "the chats are known, and where the bots live", func() bool {
		return store.has("bot_chats/machine-b", old) && store.has("bot_chats/machine-c", old) && store.has("bot_chats/machine-b", "side")
	})
	until(t, "its roster is read", func() bool { _, rosters := b.questions(); return rosters > 0 })
	if got := kept(d, "machine-b"); got != "" {
		t.Errorf("before it moves %q are kept back", got)
	}
	moves("/home/example/private/helper")
	until(t, "it moved into a blocked folder, and nobody says so", func() bool { return kept(d, "machine-b") == its })
	if got := kept(d, "machine-c"); got != "" {
		t.Errorf("%q are kept back on the other computer, where the same bot has not moved", got)
	}
	rules(d, elsewhere)
	until(t, "the rule on it is lifted, and another stands", func() bool { return kept(d, "machine-b") == "" })
	rules(d, private, elsewhere)
	until(t, "the rule is back", func() bool { return kept(d, "machine-b") == its })
	moves(old)
	until(t, "it moved out", func() bool { return kept(d, "machine-b") == "" })
	moves("/home/example/private/helper")
	until(t, "it moved in again", func() bool { return kept(d, "machine-b") == its })
	until(t, "that is written down", func() bool { return store.has("bot_chats/machine-b", `"blocked":{"bot-1"`) })
	stop()

	away := map[string]*archiveNode{"machine-b": {away: true}, "machine-c": {away: true}}
	d, stop = archiveManager(t, store, away, folders)
	want := func(what, chats string) {
		t.Helper()
		if got := kept(d, "machine-b"); got != chats {
			t.Errorf("the computer is away, %s: %q are kept back, want %q", what, got, chats)
		}
	}
	until(t, "the next manager has the computer, which is away, and keeps them back", func() bool { return kept(d, "machine-b") == its })
	rules(d)
	want("lifted", "")
	rules(d, "/srv/later")
	want("a later rule", "")
	rules(d, private, elsewhere)
	want("the same rules again", its)
	rules(d, elsewhere)
	want("one is lifted, and the other may be the reason", its)
	stop()

	d, _ = archiveManager(t, store, nodes, folders)
	until(t, "the computer is here again, and says that the other is not the reason", func() bool { return kept(d, "machine-b") == "" })
}

// What the real manager heard of a blocked bot outlasts what says nothing of it. The bot was known to live in one blocked folder and moved into
// another: with the rule on the first lifted while the computer is away, its chats stay back. So they do when the computer is here again and
// cannot find the bot, and when an older one runs there, however often it is asked. They are told when it finds the bot and that it is free.
func TestAManagerKeepsWhatItHeardOfABlockedBot(t *testing.T) {
	const old, private = "/home/example/.orca/bots/helper", "/home/example/private/*"
	store := &archiveSettings{kept: map[string]json.RawMessage{}}
	nodes := map[string]*archiveNode{"machine-b": {lives: old, open: true, listed: helpersChats(old)}}
	folders := map[string]string{"home": old, "side": "/work/site", "plain": "/work/site"}
	d, stop := archiveManager(t, store, nodes, folders)
	b := nodes["machine-b"]
	const its = "home side"
	is := func(chats string) func() bool {
		return func() bool { return keptBackOf(d, "machine-b", folders) == chats }
	}
	rules := func(folders ...string) {
		t.Helper()
		if _, err := d.EditHiddenAgentDirs(t.Context(), "machine-b", func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return blocking(folders...), nil }); err != nil {
			t.Fatal(err)
		}
	}
	stays := func(what string) { // over rosters that were asked for and heard after this
		t.Helper()
		for range 3 {
			_, before := b.questions()
			b.changes()
			until(t, what+": its roster is read", func() bool { _, rosters := b.questions(); return rosters > before })
			if !is(its)() {
				t.Errorf("%s: %q are kept back", what, keptBackOf(d, "machine-b", folders))
			}
		}
	}
	until(t, "the chats are known, and where the bot lives", func() bool { return store.has("bot_chats/machine-b", old) && store.has("bot_chats/machine-b", "side") })
	rules(old, private)
	until(t, "it lives in a blocked folder", is(its))
	b.set(func(n *archiveNode) { n.lives, n.open, n.listed = "/home/example/private/helper", false, nil })
	stays("it moved into another one")
	stop()

	d, stop = archiveManager(t, store, map[string]*archiveNode{"machine-b": {away: true}}, folders)
	until(t, "the next manager keeps them back, the computer away", is(its))
	rules(private)
	if !is(its)() {
		t.Errorf("the rule on the folder that it left is lifted: %q are kept back", keptBackOf(d, "machine-b", folders))
	}
	stop()

	b.set(func(n *archiveNode) { n.lost = true })
	d, _ = archiveManager(t, store, nodes, folders)
	until(t, "the computer is here again", func() bool { return b.goesBy(private) })
	until(t, "its chats are kept back", is(its))
	stays("the computer cannot find the bot")
	b.set(func(n *archiveNode) { n.older = true })
	stays("an older one runs there")
	b.set(func(n *archiveNode) { n.older, n.lost = false, false })
	stays("it has found the bot")
	b.set(func(n *archiveNode) { n.lives = "/home/example/.orca/bots/another" })
	b.changes()
	until(t, "the bot moved out, and its Home Chat is not listed yet", is(""))
	b.set(func(n *archiveNode) { n.lives = "/home/example/private/helper" })
	b.changes()
	until(t, "it moved in again", is(its))
	rules()
	until(t, "lifted", is(""))
}

// Two edits of the rules come close together, and the first is held up by a read on its way to the computer, so that its call goes out last. The
// computer has the rules of now after that, and the bot's chats stay back. The bot is behind a link, and no rule names that folder: that it is
// blocked is its computer's word alone, which an answer by the rules of the first edit would take back. Another computer is told nothing.
func TestAnEditThatIsHeldUpLeavesTheRulesOfNow(t *testing.T) {
	const old, private, other = "/home/example/.orca/bots/helper", "/home/example/private/*", "/srv/never-used"
	for _, open := range []bool{false, true} { // whether its Home Chat is listed, and so where it lives, which is the link
		t.Run(fmt.Sprint("open ", open), func(t *testing.T) {
			store, listed := &archiveSettings{kept: map[string]json.RawMessage{}}, helpersChats(old)
			nodes := map[string]*archiveNode{"machine-b": {lives: old, open: true, listed: listed}, "machine-c": {lives: old, open: true, listed: listed}}
			folders := map[string]string{"home": old, "side": "/work/site", "plain": "/work/site"}
			d, _ := archiveManager(t, store, nodes, folders)
			b := nodes["machine-b"]
			const its = "home side"
			is := func(chats string) func() bool {
				return func() bool { return keptBackOf(d, "machine-b", folders) == chats }
			}
			edit := func(folders ...string) {
				t.Helper()
				if _, err := d.EditHiddenAgentDirs(t.Context(), "machine-b", func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return blocking(folders...), nil }); err != nil {
					t.Fatal(err)
				}
			}
			told := func() int { b.mu.Lock(); defer b.mu.Unlock(); return b.told }
			until(t, "the chats are known, and where the bot lives", func() bool {
				return store.has("bot_chats/machine-b", old) && store.has("bot_chats/machine-b", "side") && told() > 0
			})
			edit(private, other)
			until(t, "the computer has the rules", func() bool { return b.goesBy(private, other) })
			b.set(func(n *archiveNode) {
				n.lives, n.link, n.open, n.listed = "/home/example/private/helper", "/home/example/linked", open, nil
			})
			b.changes()
			until(t, "the bot moved behind a link to a blocked folder", is(its))

			before := told()
			waits, goOn := store.holds(t, "botmux/machine-b")
			edit(other)
			<-waits
			edit(private, other)
			until(t, "the second edit is told", func() bool { return told() > before })
			goOn()
			until(t, "the first one is told", func() bool { return told() > before+1 })
			if !b.goesBy(private, other) {
				t.Error("the computer goes by the rules of the first edit")
			}
			for range 3 { // rosters that were asked for and heard after that
				_, rosters := b.questions()
				b.changes()
				until(t, "its roster is read", func() bool { _, now := b.questions(); return now > rosters })
				if !is(its)() || keptBackOf(d, "machine-c", folders) != "" {
					t.Errorf("%q are kept back, and %q on the other computer", keptBackOf(d, "machine-b", folders), keptBackOf(d, "machine-c", folders))
				}
			}
			edit(other)
			until(t, "the rule on it is lifted", is(""))
		})
	}
}

// The rules are edited while the computer connects: what it is told for that was put together before, and the edit has to wait for it. The computer
// has the rules of the edit in the end, and the server knows that it does, so what the computer says of its bot by those counts.
func TestAnEditAsTheComputerConnectsCounts(t *testing.T) {
	const old, private, other, key = "/home/example/.orca/bots/helper", "/home/example/private/*", "/srv/never-used", "botmux/machine-b"
	raw, _ := json.Marshal(blocking(other))
	store := &archiveSettings{kept: map[string]json.RawMessage{"agent_dirs_hidden/machine-b": raw}}
	nodes := map[string]*archiveNode{"machine-b": {lives: "/home/example/private/helper", listed: helpersChats(old)}}
	folders := map[string]string{"home": old, "side": "/work/site", "plain": "/work/site"}
	waits, goOn := store.holds(t, key)
	d, _ := archiveManager(t, store, nodes, folders)
	<-waits
	if _, err := d.EditHiddenAgentDirs(t.Context(), "machine-b", func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return blocking(private, other), nil }); err != nil {
		t.Fatal(err)
	}
	until(t, "the edit is ready to go", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return store.read[key] > 1 })
	goOn()
	until(t, "the computer has the rules of the edit", func() bool { return nodes["machine-b"].goesBy(private, other) })
	until(t, "the bot's chats are kept back", func() bool { return keptBackOf(d, "machine-b", folders) == "home side" })
}

// quietHub is a hub that has nothing to say.
type quietHub struct{}

func (quietHub) Call(_ context.Context, _ string, _, out any) error {
	if out == nil {
		return nil
	}
	return json.Unmarshal([]byte(`{}`), out)
}
func (quietHub) Notify(string, any) error { return nil }
