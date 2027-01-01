package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The quota-scope precedence rule lives in the quota owner; this root case
// verifies the node-bound Claude/Codex profile sources feed it correctly. The
// owner-side table runs with local fakes in agentexec/usagequota.
func TestTerminalQuotaScopeWiredToProfileSources(t *testing.T) {
	home := t.TempDir()
	claudePath := filepath.Join(home, ".claude", "projects", "-home", "s1.jsonl")
	codexHome := filepath.Join(home, ".codex")
	n := &Node{home: home, allowTempCodexHomes: true}
	resetCodexPool(n)
	const thread = "abcdef01-1111-4222-8000-000000000020"
	fixtureSource(n.codexPool, thread, codexdaemon.NewSource(codexHome, thread, ""))
	n.localTranscripts.Paths().Replace(map[string]string{"s1": claudePath}, nil)
	for _, tc := range []struct {
		id, agent, want string
	}{
		{"s1", "claude", usagequota.ProfileScopeForDir("claude", filepath.Join(home, ".claude"), realPath)},
		{"s1", "", usagequota.ProfileScopeForDir("claude", filepath.Join(home, ".claude"), realPath)},
		{thread, "codex", usagequota.ProfileScopeForDir("codex", codexHome, realPath)},
		{"s1", "cursor", ""},
		{"missing", "codex", ""},
	} {
		row := proto.Session{SessionID: tc.id, Agent: tc.agent, TurnErrorKind: proto.TurnErrorUsageLimit}
		n.setTerminalQuotaScope(&row)
		if got := row.QuotaScope(); got != tc.want {
			t.Fatalf("%s/%s scope %q, want %q", tc.id, tc.agent, got, tc.want)
		}
	}
}

func TestAgyProfileRuntimeScopeSurvivesUpdatesHistoryAndReconnect(t *testing.T) {
	host := linkRuntime(t, newRuntimeDir(), nil, 0, runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent})
	node := &Node{state: newRecords()}
	row := proto.Session{SessionID: "agy-limited", Launcher: "agy", TurnErrorKind: proto.TurnErrorUsageLimit}
	offline := normalizeRuntimeSessions(host, []proto.Session{row})[0]
	recordtest.Load(node.state, map[string]recordtest.Row{row.SessionID: {Launcher: "agy@work"}})
	node.decorateState(&offline, false)
	live := firstRow(node.normalizeRuntimeSessionsWithForkDenied(host, []proto.Session{row}, nil))
	history := firstRow(node.normalizeRuntimeRowsWithForkDenied(host, []proto.Session{row}, func(_, text string) string { return text }, nil))
	row.Launcher, row.TurnErrorKind = "", ""
	recovered := firstRow(node.normalizeRuntimeSessionsWithForkDenied(host, []proto.Session{row}, nil))
	for _, session := range []proto.Session{offline, live, history, recovered} {
		if session.Launcher != "agy@work" || session.QuotaScope() != "agy-profile:work" {
			t.Fatalf("launcher %q, scope %q", session.Launcher, session.QuotaScope())
		}
	}
}

func TestCodexAliasQuotaScopesUseConfiguredHomes(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	aliases, _ := launchers.ParseCodexAliases("one\x1fCODEX_HOME=" + first + "\x1fcodex\x1f\x1etwo\x1fCODEX_HOME=" + second + "\x1fcodex\x1f")
	if len(aliases) != 2 || aliases[0].QuotaScope != usagequota.ProfileScopeForDir("codex", first, realPath) ||
		aliases[1].QuotaScope != usagequota.ProfileScopeForDir("codex", second, realPath) || aliases[0].QuotaScope == aliases[1].QuotaScope {
		t.Fatalf("Codex accounts: %+v", aliases)
	}
}

func firstRow(rows []proto.Session, _ runtimeowner.RowNotes) proto.Session { return rows[0] }
