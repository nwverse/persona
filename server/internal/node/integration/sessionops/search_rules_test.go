//go:build !windows

package sessionops_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/proto"
)

// searched is a node's home with sessions at rest, which nothing touches after they were written: two of Claude's and one of Codex's in a
// folder of bots, and one of each elsewhere.
type searched struct {
	*testNode
	bots, claude string
	rollout      func(codexHome, id, folder string) // writes one of Codex's
}

const (
	botsKept, botsOther, botsCodex = "11111111-2222-4333-8444-000000000001", "11111111-2222-4333-8444-000000000002", "11111111-2222-4333-8444-000000000003"
	siteClaude, siteCodex          = "11111111-2222-4333-8444-000000000004", "11111111-2222-4333-8444-000000000005"
)

func searchedNode(t *testing.T) searched {
	t.Helper()
	n := startNode(t, nil)
	home := filepath.Dir(n.codexHome)
	s := searched{testNode: n, bots: filepath.Join(home, "bots"), claude: filepath.Join(home, ".claude", "projects")}
	at := time.Now().Add(-48 * time.Hour)
	write := func(path string, lines ...string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for id, folder := range map[string]string{botsKept: s.bots, botsOther: filepath.Join(s.bots, "notes"), siteClaude: filepath.Join(home, "site")} {
		write(filepath.Join(s.claude, "p-"+id[len(id)-1:], id+".jsonl"),
			fmt.Sprintf(`{"type":"user","uuid":"u","sessionId":%q,"timestamp":"2026-12-20T10:00:00Z","cwd":%q,"entrypoint":"cli","message":{"role":"user","content":"look for quokka7"}}`, id, folder),
			fmt.Sprintf(`{"type":"assistant","uuid":"a","parentUuid":"u","sessionId":%q,"timestamp":"2026-12-20T10:00:01Z","cwd":%q,"entrypoint":"cli","message":{"role":"assistant","content":[{"type":"text","text":"here is quokka7"}]}}`, id, folder))
	}
	s.rollout = func(codexHome, id, folder string) {
		write(filepath.Join(codexHome, "sessions", at.Format("2006/01/02"), "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+id+".jsonl"),
			fmt.Sprintf(`{"timestamp":"2026-12-20T10:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"codex_cli_rs","source":"cli"}}`, id, folder),
			`{"timestamp":"2026-12-20T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"i0","content":[{"type":"text","text":"look for quokka7"}]}}}`)
	}
	s.rollout(n.codexHome, botsCodex, s.bots)
	s.rollout(n.codexHome, siteCodex, filepath.Join(home, "site"))
	return s
}

// book is what the node's book of Orca's chats has.
func (s searched) book(t *testing.T, chats ...map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(chats)
	if err := os.WriteFile(orca.BookPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// finds are the sessions that a search has the words of.
func (s searched) finds() (ids []string, err error) {
	var reply devicewire.SessionsSearchReply
	err = s.hub.Call(s.ctx, devicewire.MethodSessionsSearch, devicewire.SessionsSearchParams{Query: "quokka7", BudgetMS: 5000}, &reply)
	for _, found := range reply.Sessions {
		ids = append(ids, found.SessionID.String())
	}
	slices.Sort(ids)
	return ids, err
}

func (s searched) configures(more map[string]any) {
	s.t.Helper()
	if err := s.hub.Call(s.ctx, "node.configure", more, nil); err != nil {
		s.t.Fatal(err)
	}
}

// A search goes by the rules, the kept sessions and the filters of now, whatever it found before, with no file changed in between: a session
// that was left out is found once nothing keeps it out, and one that was found is not once something does. It is the same for every agent.
func TestASearchGoesByTheRulesOfNow(t *testing.T) {
	s := searchedNode(t)
	s.configure()
	want := func(what string, want ...string) {
		t.Helper()
		if got, err := s.finds(); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: found %q (%v), want %q", what, got, err, want)
		}
	}
	none, all := []string{}, []string{botsKept, botsOther, botsCodex, siteClaude, siteCodex}
	block := func(folders ...string) { s.configures(map[string]any{"agent_dirs_blocked": append(none, folders...)}) }
	keep := func(ids ...string) { s.configures(map[string]any{"keep_sessions": append(none, ids...)}) }
	block(s.bots)
	want("the folder is blocked before the first search", siteClaude, siteCodex)
	keep(botsKept, botsCodex)
	want("two there are kept from now on", botsKept, botsCodex, siteClaude, siteCodex)
	keep()
	want("and no more", siteClaude, siteCodex)
	block()
	want("lifted", all...)
	block(s.bots)
	want("blocked again, after a search found them", siteClaude, siteCodex)
	block()
	want("lifted again", all...)
	s.configures(map[string]any{"agent_filters": []proto.AgentFilter{{Agents: []string{"claude"}, FirstMessagePrefixes: []string{"look for"}}}})
	want("another platform's runs, of Claude", botsCodex, siteCodex)
	s.configures(map[string]any{"agent_filters": []proto.AgentFilter{}})
	want("no filter any more", all...)
}

// A computer that has just connected may be asked before it has the rules of now. It answers by them, not by those it had.
func TestASearchWaitsForTheRules(t *testing.T) {
	s := searchedNode(t)
	type answer struct {
		ids []string
		err error
	}
	got := make(chan answer, 1)
	go func() { ids, err := s.finds(); got <- answer{ids, err} }()
	var info json.RawMessage
	if err := s.hub.Call(s.ctx, "node.info", map[string]any{}, &info); err != nil { // the node has read what was asked before
		t.Fatal(err)
	}
	s.configures(map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{"homes": []string{s.codexHome}, "legacy_home": s.codexHome, "discovery": false},
		"agent_dirs_blocked": []string{s.bots}, "keep_sessions": []string{botsKept}})
	if a := <-got; a.err != nil || !slices.Equal(a.ids, []string{botsKept, siteClaude, siteCodex}) {
		t.Errorf("asked before the rules were there: %q, %v", a.ids, a.err)
	}
}

// A blocked bot's Codex chat is left out of the history and of a search in whichever Codex homes its rollout is, also when it works in a
// folder that no rule names, and nobody has listed it yet. The node lists a thread of another home than the default one by an id of its own,
// and by that id it says whose chat it is and refuses every call about it. An ordinary session in the same home and folder is told all the
// while, and the chat is told again after the lift, with no file changed.
func TestABlockedBotsCodexChatInAnyHome(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	s := searchedNode(t)
	base := filepath.Dir(s.codexHome)
	site, homes := filepath.Join(base, "site"), []string{s.codexHome, filepath.Join(base, "codex-of-work"), filepath.Join(base, "codex-of-play")}
	const side, plain = "11111111-2222-4333-8444-000000000006", "11111111-2222-4333-8444-000000000007"
	var sides, plains []string
	for _, codexHome := range homes {
		s.rollout(codexHome, side, site)
		s.rollout(codexHome, plain, site)
		sides, plains = append(sides, codexhome.SourceID(codexHome, side, s.codexHome)), append(plains, codexhome.SourceID(codexHome, plain, s.codexHome))
	}
	s.book(t, map[string]any{"orca": "home", "persona": "home", "agent": "claude", "cwd": s.bots, "bot_id": "b1", "bot": "Helper", "home": true},
		map[string]any{"orca": "side", "persona": "side", "agent": "codex", "provider": side, "cwd": site, "bot_id": "b1", "bot": "Helper"},
		map[string]any{"orca": "other", "persona": "other", "agent": "claude", "provider": plain, "cwd": site, "bot_id": "b1", "bot": "Helper"}) // no thread of Codex's
	s.configures(map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{"homes": homes, "legacy_home": s.codexHome, "discovery": false}})
	want := func(what string, told bool) {
		t.Helper()
		found, err := s.finds()
		var page struct {
			Rows []proto.Session `json:"rows"`
		}
		if err := s.hub.Call(s.ctx, "sessions.history", map[string]any{"since": "2026-01-01T00:00:00Z"}, &page); err != nil {
			t.Fatal(err)
		}
		for i, id := range slices.Concat(sides, plains[1:]) {
			told := told || i >= len(sides)
			listed := slices.ContainsFunc(page.Rows, func(r proto.Session) bool { return r.SessionID == id })
			read := s.ask("session.items", id, nil)
			if err != nil || slices.Contains(found, id) != told || listed != told || (read.code == proto.CodeBotBlocked) == told || told && !strings.Contains(read.result, "quokka7") {
				t.Errorf("%s: %s: found by a search: %t (%v), in the history: %t, read by its id: %+v", what, id, slices.Contains(found, id), err, listed, read)
			}
		}
	}
	want("no rule", true)
	s.configures(map[string]any{"agent_dirs_blocked": []string{s.bots}})
	want("the bot's folder is blocked", false)
	var whose proto.SessionsBots
	if err := s.hub.Call(s.ctx, proto.MethodSessionsBots, map[string]any{"sessions": append(slices.Clone(sides), plains[1])}, &whose); err != nil || len(whose.Chats) != len(sides) ||
		slices.ContainsFunc(whose.Chats, func(c proto.SessionOfBot) bool {
			return !slices.Contains(sides, c.SessionID.String()) || c.Bot.ID != "b1" || c.Home != s.bots
		}) {
		t.Errorf("whose chats they are: %+v, %v", whose, err)
	}
	s.configures(map[string]any{"agent_dirs_blocked": []string{}})
	want("lifted", true)
}

// A chat of the Codex App's that has no rollout is searched in what the node wrote of the App's database. It goes by the rules of now as any
// session at rest does, in each Codex home and by the id that it is listed by there: in a blocked folder it is found only when the hub keeps
// it, and it is found again after the lift. The App's rows and what was written of them are made up, so this needs no sqlite3.
func TestASearchOfTheCodexAppGoesByTheRulesOfNow(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	s := searchedNode(t)
	const inside, outside = "019a0000-0000-7000-8000-0000000000a1", "019a0000-0000-7000-8000-0000000000a2"
	homes := []string{s.codexHome, filepath.Join(filepath.Dir(s.codexHome), "codex-of-work")}
	var insides, outsides []string
	for _, home := range homes {
		rows := map[string]appdb.Thread{inside: {ID: inside, Title: "App chat", Cwd: filepath.Join(s.bots, "site"), UpdatedAtMs: 1}, outside: {ID: outside, Title: "App chat", Cwd: "/work/open", UpdatedAtMs: 1}}
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		appdb.StateRows.Begin(home, time.Now().Add(time.Hour), true, false)
		appdb.StateRows.Finish(home, "made up", home, nil, rows, nil)
		t.Cleanup(func() { appdb.StateRows.Invalidate(home) })
		for id := range rows {
			written := filepath.Join(filepath.Dir(s.socket), "codex-app-history", codexhome.CodexHomeTag(home)+"-"+id+".jsonl")
			if err := os.MkdirAll(filepath.Dir(written), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(written, []byte(`{"timestamp":"2026-12-20T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"i0","content":[{"type":"text","text":"look for quokka7"}]}}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		insides, outsides = append(insides, codexhome.SourceID(home, inside, s.codexHome)), append(outsides, codexhome.SourceID(home, outside, s.codexHome))
	}
	s.configures(map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{"homes": homes, "legacy_home": s.codexHome, "discovery": false}})
	want := func(what string, told ...string) {
		t.Helper()
		found, err := s.finds()
		for _, id := range slices.Concat(insides, outsides) {
			if err != nil || slices.Contains(found, id) != (slices.Contains(told, id) || slices.Contains(outsides, id)) {
				t.Errorf("%s: %s is found: %t, %v", what, id, slices.Contains(found, id), err)
			}
		}
	}
	want("no rule", insides...)
	s.configures(map[string]any{"agent_dirs_blocked": []string{s.bots + "/*"}})
	want("its folder is blocked")
	s.configures(map[string]any{"keep_sessions": insides[1:]})
	want("the hub keeps the one of the second home", insides[1])
	s.configures(map[string]any{"keep_sessions": []string{}, "agent_dirs_blocked": []string{}})
	want("lifted", insides...)
}
