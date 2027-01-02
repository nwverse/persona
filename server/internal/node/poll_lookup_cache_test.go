package node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const pollAgyFirst = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Check"}` + "\n" +
	`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":100,"output_tokens":10,"content":"First"}` + "\n"
const pollAgySecond = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":200,"output_tokens":20,"content":"Second"}` + "\n"

func TestSessionListMatchesColdAgyMetadata(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	first := agyTestFile(t, n.agyDataRoot(), agyTestID, pollAgyFirst)
	second := agyTestFile(t, n.agyDataRoot(), agyOtherTestID, pollAgyFirst+pollAgySecond)
	old := time.Now().Add(-time.Hour)
	for i, file := range []string{first, second} {
		at := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID), agyTestAgent("w1:p2", home, agyOtherTestID))
	n.agyLocal = agy.Local{} // a fresh owner gives a cold list pass
	list := func(pass *listRound) string {
		t.Helper()
		rows := n.BuildRows(context.Background(), false, pass)
		if len(rows) != 2 || rows[0].OutputTokensValue() != 30 || rows[1].OutputTokensValue() != 10 {
			t.Fatalf("expected both transcript-backed rows in newest-first order: %+v", rows)
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	cold := list(nil)
	pass := newListRound()
	if warm := list(pass); warm != cold {
		t.Fatalf("session rows changed on a warm pass\n got %s\nwant %s", warm, cold)
	}
	if len(pass.agy.agyMetas) != 2 || !pass.agy.agyMetas[agyTestID].readable || !pass.agy.agyMetas[agyOtherTestID].readable {
		t.Fatal("the list pass did not retain both transcript lookups")
	}
}

func TestAgyListPassReadsMetadataOncePerConversation(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: t.TempDir()}
	dir := n.agyDataRoot()
	file := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	queries := 0
	read := func(conversation string) (agy.SessionMeta, bool) {
		queries++
		return n.agyTranscriptMeta(conversation)
	}
	check := func(pass *listRound, conversation string, wantOutput int, wantReadable bool) {
		t.Helper()
		meta, readable := pass.agyFacts().agyMetaOf(conversation, read)
		if meta.OutputTokens() != wantOutput || readable != wantReadable {
			t.Fatalf("metadata = (%d, %t), want (%d, %t)", meta.OutputTokens(), readable, wantOutput, wantReadable)
		}
	}
	first := newListRound()
	check(first, agyTestID, 10, true)
	check(first, agyOtherTestID, 0, false)
	agyTestAppend(t, file, pollAgySecond)
	agyTestFile(t, dir, agyOtherTestID, pollAgyFirst)
	for range 3 {
		check(first, agyTestID, 10, true)
		check(first, agyOtherTestID, 0, false)
	}
	if queries != 2 {
		t.Fatalf("first round made %d metadata queries, want 2", queries)
	}
	second := newListRound()
	check(second, agyTestID, 30, true)
	check(second, agyOtherTestID, 10, true)
	if queries != 4 {
		t.Fatalf("two rounds made %d metadata queries, want 4", queries)
	}
}

func TestAgyListCompactionRefreshesPassMetadata(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: t.TempDir()}
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, pollAgyFirst)
	pass := newListRound()
	if meta, ok := n.agyTranscriptMetaForList(agyTestID, pass.agyFacts()); !ok || meta.OutputTokens() != 10 {
		t.Fatal("could not warm the list pass")
	}
	agyTestAppend(t, file, pollAgySecond)
	id := agyAgent + "-" + agyTestID
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		t.Fatal("could not acquire the typing lock")
	}
	defer unlock()
	if cursor := n.observeAgyCompactionsLockedIn(id, false, pass.agyFacts()); cursor == nil {
		t.Fatal("compaction observation did not read the transcript")
	}
	if meta, ok := n.agyTranscriptMetaForList(agyTestID, pass.agyFacts()); !ok || meta.OutputTokens() != 30 {
		t.Fatalf("metadata after the locked observation = (%d, %t), want (30, true)", meta.OutputTokens(), ok)
	}
}

// codexDirBlockedBeforePollCache reproduces the previous ordering for the per-row baseline.
func codexDirBlockedBeforePollCache(n *Node, home string, blocked []string) bool {

	patterns := slices.Clone(blocked)
	def := canonicalCodexHome(n.codexHome(), n.home)
	legacy := n.codexPool.Inventory().LegacyHome

	if len(patterns) == 0 {
		return false
	}
	return codexhome.BlockedCanonical(n.home, home, canonicalCodexHome(home, n.home), def, legacy, patterns, func(raw string) string {
		return canonicalCodexHome(raw, n.home)
	})
}

func BenchmarkCodexPollDirectoryFilter(b *testing.B) {
	n := &Node{home: b.TempDir(), codexPool: codexdaemon.NewRegistry()}
	n.bindCodex()
	home := n.codexHome()
	if err := os.Mkdir(home, 0o700); err != nil {
		b.Fatal(err)
	}
	for _, config := range []struct {
		name     string
		patterns []string
	}{
		{"empty-blocklist", nil},
		{"configured-blocklist", []string{home}},
	} {
		b.Run(config.name, func(b *testing.B) {
			n.codexPool.SetBlockedDirs(config.patterns)
			b.Run("before", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					for range 400 {
						if codexDirBlockedBeforePollCache(n, home, config.patterns) {
							b.Fatal("default home was blocked")
						}
					}
				}
			})
			b.Run("list-pass", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					pass := newListRound()
					for range 400 {
						if n.codexPool.DirBlocked(home, pass.files().RealPath) {
							b.Fatal("default home was blocked")
						}
					}
				}
			})
		})
	}
}

func BenchmarkAgyPollTranscriptMetadata(b *testing.B) {
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, conversations := agyScaleNode(b, 20, 6)
	dir, now := n.agyDataRoot(), time.Now()
	for _, id := range conversations {
		if _, ok := n.agyTranscriptMetaIn(dir, id, now, agyTranscriptPath); !ok {
			b.Fatal("could not warm the cache")
		}
	}
	for _, name := range []string{"validated", "list-pass"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var pass *listRound
				if name == "list-pass" {
					pass = newListRound()
				}
				for _, id := range conversations {
					for range 3 {
						if _, ok := n.agyTranscriptMetaForList(id, pass.agyFacts()); !ok {
							b.Fatal("unreadable export")
						}
					}
				}
			}
		})
	}
}

func BenchmarkListAssistantChecks(b *testing.B) {
	n, home := testNode(b)
	n.hosts = herdrHosts(nil)
	b.Setenv("PERSONA_HOME", n.dir)
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "agy"))
	b.Setenv("CLAUDE_CONFIG_DIR", "")
	now := time.Now()
	mkdir := func(path string) {
		b.Helper()
		if err := os.MkdirAll(path, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	roomRoot := filepath.Join(home, "rooms")
	mkdir(roomRoot)
	if err := os.Symlink(roomRoot, filepath.Join(n.dir, "guest-meeting")); err != nil {
		b.Fatal(err)
	}
	const runtimeCount, stoppedCount = 8, 50
	var fixture [runtimeCount + stoppedCount]proto.Session
	for i := range runtimeCount {
		conversation := fmt.Sprintf("11111111-1111-4111-8111-%012d", i)
		id := "agy-" + conversation
		room := filepath.Join(roomRoot, conversation)
		mkdir(room)
		recordtest.Put(n.state, id, recordtest.Row{Cwd: room, Launcher: agyAgent})
		fixture[i] = proto.Session{SessionID: id, Cwd: room, Agent: agyAgent, SourceKind: proto.SourceRuntime, Status: proto.StatusDone, UpdatedAt: now}
	}
	n.runtimes = newRuntimeDir()
	h := linkRuntime(b, n.runtimes, nil, 0, runtimewire.Hello{Runtime: agyRuntimeID})
	n.runtimes.SetSessions(h, fixture[:runtimeCount])
	for i := range stoppedCount {
		id := fmt.Sprintf("22222222-2222-4222-8222-%012d", i)
		cwd := filepath.Join(home, fmt.Sprintf("project-%d", i%5))
		mkdir(cwd)
		projects := filepath.Join(home, ".claude", "projects", projectName(cwd))
		mkdir(projects)
		path := filepath.Join(projects, id+".jsonl")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			b.Fatal(err)
		}
		n.localTranscripts.Paths().SetNow(id, path)
		recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd})
		fixture[runtimeCount+i] = proto.Session{SessionID: id, Cwd: cwd, Agent: "claude", Status: proto.StatusOffline}
	}

	b.Run("outside_pass", func(b *testing.B) {
		b.ReportAllocs()
		rows := fixture
		for b.Loop() {
			rows = fixture
			for _, s := range n.BoundQuietAgyAssistantsIn(rows[:runtimeCount], now, nil) {
				n.runtimeAssistant(s.SessionID)
			}
			for i := runtimeCount; i < len(rows); i++ {
				n.MarkStoppedIn(&rows[i], nil)
			}
			n.markAgyExitedIn(rows[:], nil)
		}
	})
	b.Run("in_pass", func(b *testing.B) {
		b.ReportAllocs()
		rows := fixture
		for b.Loop() {
			rows = fixture
			pass := newListRound()
			for _, s := range n.BoundQuietAgyAssistantsIn(rows[:runtimeCount], now, pass) {
				n.runtimeAssistantIn(s.SessionID, pass)
			}
			for i := runtimeCount; i < len(rows); i++ {
				n.MarkStoppedIn(&rows[i], pass)
			}
			n.markAgyExitedIn(rows[:], pass)
		}
	})
}
