package devices_test

import (
	"context"
	"encoding/json"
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
// was asked.
type archiveNode struct {
	mu      sync.Mutex
	roster  proto.OrcaBotRoster
	refuses bool // it does not give its roster
	rosters int
	whose   proto.SessionsBots
	asked   []string
	peer    *rpc.Peer
}

func (n *archiveNode) dial(context.Context) (net.Conn, error) {
	ours, its := net.Pipe()
	p := rpc.New("node", its)
	p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		switch method {
		case "node.info":
			return proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Home: "/home/example", Version: "test", Protocol: nodeproto.Version,
				Capabilities: []string{nodeproto.Sessions, nodeproto.OrcaBots}}, nil
		case "sessions.list":
			return map[string]any{"sessions": []proto.Session{}}, nil
		case "agentbot.roster":
			if n.rosters++; n.refuses {
				return nil, &rpc.Error{Code: "unavailable", Message: "bots are unavailable"}
			}
			return n.roster, nil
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
}

func (s *archiveSettings) Setting(_ context.Context, key string, out any) (bool, error) {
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
	var h *extmgr.Manager
	d := devices.New(devices.Options{Store: store, Hub: quietHub{},
		DialNode:               func(machine string) func(context.Context) (net.Conn, error) { return nodes[machine].dial },
		OnEvent:                func(machine, event string, params json.RawMessage) bool { return h.NodeEvent(machine, event, params) }, // as managerhost has it
		HiddenAgentDirsChanged: func(machine string) { h.NodeEvent(machine, proto.EventOrcaBotsChanged, nil) },                          // and this
		ArchivedRow: func(_, session string) (proto.Session, bool, bool) {
			folder, ok := folders[session]
			return proto.Session{SessionID: session, Cwd: folder}, ok, true
		}})
	h = extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Devices: d})
	var machines []json.RawMessage
	for id := range nodes {
		raw, _ := json.Marshal(devices.MachineConfig{ID: id, Name: id, Kind: "local"})
		machines = append(machines, raw)
	}
	d.Configure(devicewire.Config{Machines: machines})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	t.Cleanup(func() { cancel(); running.Wait() })
	running.Go(func() { _ = h.Run(ctx) })
	<-h.Started()
	running.Go(func() { _ = d.Run(ctx) })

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
	event := func(n *archiveNode) {
		n.mu.Lock()
		peer := n.peer
		n.mu.Unlock()
		_ = peer.Notify(proto.EventOrcaBotsChanged, map[string]any{})
	}
	event(b)
	until(t, "its computer says whose the chat is", func() bool { return !told("machine-b", "bots") })
	if asked, _ := b.questions(); asked != "bots plain" || !told("machine-b", "plain") || !told("machine-c", "bots") || !told("machine-c", "plain") {
		t.Errorf("asked about %q; told: the ordinary one %t, and on the other computer %t %t", asked, told("machine-b", "plain"), told("machine-c", "bots"), told("machine-c", "plain"))
	}

	// The bots change, also without an answer. What comes after that is asked about, and nothing before it again.
	for i := range 4 {
		b.set(func(n *archiveNode) { n.refuses = i%2 == 1 })
		_, before := b.questions()
		event(b)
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
		event(b)
	}
	lives("/home/example/.orca/bots/elsewhere", false)
	until(t, "the bot moved out of the blocked folder", func() bool { return told("machine-b", "bots") })
	lives("/home/example/.orca/bots/helper", true)
	until(t, "it moved back", func() bool { return !told("machine-b", "bots") })
	b.set(func(n *archiveNode) { n.refuses = true })
	for range 2 { // the second is read once the first refusal has been dealt with
		_, before := b.questions()
		event(b)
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

// quietHub is a hub that has nothing to say.
type quietHub struct{}

func (quietHub) Call(_ context.Context, _ string, _, out any) error {
	if out == nil {
		return nil
	}
	return json.Unmarshal([]byte(`{}`), out)
}
func (quietHub) Notify(string, any) error { return nil }
