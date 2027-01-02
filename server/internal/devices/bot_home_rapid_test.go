package devices

import (
	"encoding/json"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// writtenDown waits until what was learned of m's bots is in the store.
func writtenDown(rt *rapid.T, m *Machine) {
	c := &m.botChats
	for busy, end := true, time.Now().Add(10*time.Second); busy; runtime.Gosched() {
		if time.Now().After(end) {
			rt.Fatalf("what was learned on %s is not written", m.cfg.ID)
		}
		c.mu.Lock()
		busy = c.changed || c.writing
		c.mu.Unlock()
	}
}

// Invariant: a known chat of a bot's is kept back exactly while a rule of its computer's blocks the folder that it worked in, or the one that
// the bot was last said to live in there. A list with its Home Chat says that, its roster, and the answer about a chat. What says nothing of it
// changes nothing: a roster without the bot or its folder, one that cannot be read, an Orca that does not run, an answer without a home, and a
// new manager. (That its computer says that it is blocked is TestRapidWhatAComputerSaysOfABlockedBot's.) An ordinary session in the same folder is always told, and so is what only another computer, or another bot of the same name, is
// the reason for.
func TestRapidABotsKnownChatsGoByWhereItWasLastSaidToLive(t *testing.T) {
	const site = "/work/site"
	folders, bots, computers := []string{"/bots/a", "/bots/b", "/bots/c", site}, []proto.BotID{"b1", "b2"}, []string{"mac", "win"}
	chatOf := func(bot proto.BotID) string { return "chat of " + string(bot) }
	kept, told := 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		st := newMemStore()
		lives, rule := map[string]map[proto.BotID]string{"mac": {}, "win": {}}, map[string]string{}
		var d *Devices
		start := func() {
			d = newTestDevices(t)
			d.opts.Store = st
			for _, id := range computers {
				offlineMachine(d, id, id)
			}
		}
		written := func() {
			for _, id := range computers {
				writtenDown(rt, d.machineByID(id))
			}
		}
		list := func(m *Machine, session string, bot proto.BotID, folder string, home bool) {
			row := proto.Session{SessionID: session, Cwd: folder}
			row.SetBot(&proto.BotRef{ID: bot, Name: "Helper", Home: home})
			m.takeRows([]proto.Session{row, {SessionID: "plain", Cwd: site}})
		}
		start()
		for _, id := range computers {
			for _, bot := range bots {
				list(d.machineByID(id), chatOf(bot), bot, site, false)
			}
		}
		for range rapid.IntRange(1, 25).Draw(rt, "steps") {
			id, bot, folder := rapid.SampledFrom(computers).Draw(rt, "computer"), rapid.SampledFrom(bots).Draw(rt, "bot"), rapid.SampledFrom(folders[:3]).Draw(rt, "folder")
			m := d.machineByID(id)
			switch rapid.SampledFrom([]string{"list", "roster", "roster", "no roster", "answer", "rule", "restart"}).Draw(rt, "what") {
			case "list":
				list(m, "home of "+string(bot), bot, folder, true)
				lives[id][bot] = folder
			case "roster":
				roster := proto.OrcaBotRoster{Running: true}
				for _, bot := range bots {
					switch says := rapid.SampledFrom([]string{"", "-", folders[0], folders[1], folders[2]}).Draw(rt, "roster says"); says {
					case "-": // it does not have the bot
					case "":
						roster.Bots = append(roster.Bots, proto.OrcaBot{BotID: proto.OrcaRef(bot), Name: "Helper"})
					default:
						roster.Bots = append(roster.Bots, proto.OrcaBot{BotID: proto.OrcaRef(bot), Name: "Helper", Folder: says})
						lives[id][bot] = says
					}
				}
				raw, _ := json.Marshal(roster)
				m.asksRoster("agentbot.roster", nil)(raw)
			case "no roster":
				raw, _ := json.Marshal(proto.OrcaBotRoster{Bots: []proto.OrcaBot{{BotID: proto.OrcaRef(bot), Folder: folder}}}) // its Orca does not run
				m.asksRoster("agentbot.roster", nil)(rapid.SampledFrom([]json.RawMessage{raw, nil, json.RawMessage(`"busy"`)}).Draw(rt, "instead"))
			case "answer":
				home := rapid.SampledFrom([]string{folder, ""}).Draw(rt, "home")
				m.botChats.mu.Lock()
				m.botChats.put(chatOf(bot), botChat{Bot: proto.BotRef{ID: bot, Name: "Helper"}, Folder: site, Seen: time.Now()}, home)
				m.botChats.mu.Unlock()
				m.keepBotChats()
				if home != "" {
					lives[id][bot] = home
				}
			case "rule":
				rule[id] = rapid.SampledFrom(append([]string{""}, folders...)).Draw(rt, "blocks")
				block(t, m, rule[id])
			case "restart":
				written()
				start()
			}
			for _, id := range computers {
				withheld := d.Withholds(id)
				is := func(session string) bool {
					return withheld != nil && withheld(&proto.Session{SessionID: session, Cwd: site})
				}
				for _, bot := range bots {
					want := rule[id] != "" && (rule[id] == lives[id][bot] || rule[id] == site)
					if got := is(chatOf(bot)); got != want {
						rt.Fatalf("%s on %s, which was last said to live in %q, with a rule on %q: kept back %t", bot, id, lives[id][bot], rule[id], got)
					}
					if want {
						kept++
					} else {
						told++
					}
				}
				if is("plain") {
					rt.Fatalf("an ordinary session on %s is kept back, with a rule on %q", id, rule[id])
				}
			}
		}
		written()
	})
	if kept == 0 || told == 0 {
		t.Errorf("seen kept back %d times, told %d times", kept, told)
	}
}
