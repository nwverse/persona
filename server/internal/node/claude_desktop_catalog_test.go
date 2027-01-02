//go:build !node_shard || node_claude

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func desktopEnvironmentFixture(id, name, cwd string, additional ...string) map[string]any {
	return map[string]any{"id": id, "name": name, "createdAt": 1, "lastUsedAt": 2,
		"target": map[string]any{"kind": "local", "cwd": cwd, "additionalFolders": additional}, "settings": map[string]any{}}
}

func TestClaudeNativeEnvironmentMembershipUsesProfileAndAccount(t *testing.T) {
	n, home := testNode(t)
	home = resolved(t, home) // as in TestClaudeNativeEnvironmentsWithoutSessions
	n.home = home
	n.transcriptMetaCache.ClearMetaAndScans()
	first, second := useDesktopDirs(t)
	original, running := filepath.Join(home, "original"), filepath.Join(home, "worktree")
	for _, dir := range []string{original, running} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, profile := range []string{first, second} {
		name := "Other profile"
		if profile == first {
			name = "My native project"
		}
		desktopCatalogJSON(t, filepath.Join(profile, "ccd-session-presets.json"), map[string]any{
			"byAccount": map[string]any{
				"account": map[string]any{"presets": []any{desktopEnvironmentFixture("saved", name, original)}},
				"another": map[string]any{"presets": []any{desktopEnvironmentFixture("saved", "Other account", original)}},
			},
		})
	}
	entry := filepath.Join(first, "claude-code-sessions", "account", "org", "local_"+sidA+".json")
	desktopCatalogJSON(t, entry, map[string]any{"sessionId": "local_" + sidA, "cliSessionId": sidA,
		"cwd": running, "originCwd": original, "startedFromEnvironmentId": "saved", "title": "Session title", "scheduledTaskId": "daily"})
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "cwd": running, "entrypoint": "claude-desktop",
		"message": map[string]string{"role": "user", "content": "Synthetic request"}})
	writeTranscript(t, home, running, sidA, time.Now(), string(line), `{"type":"custom-title","customTitle":"Session title"}`)
	index := desktop.ReadIndex(home)
	wantID := desktop.EnvironmentID(first, "account", "saved")
	if got := index.About[sidA].Environment; got != wantID {
		t.Fatalf("native membership = %q, want %q", got, wantID)
	}
	for _, live := range []bool{false, true} {
		var rows []proto.Session
		if live {
			recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: running})
			rows = n.claudeSessions([]claudeProc{{SessionID: sidA, Kind: "interactive", Entrypoint: "claude-desktop", Cwd: running, Status: "busy"}}, nil, nil, nil, nil)
		} else {
			rows = n.scanOffline()
		}
		s := byID(rows)[sidA]
		if s.SpaceID != wantID || s.SpaceName != "My native project" || s.SpaceKind != proto.SourceClaudeDesktop ||
			s.RepoRoot != original || s.Cwd != running || s.Title != "Session title" || !s.AgentIntroduced() {
			t.Errorf("live=%v native placement = %+v", live, s)
		}
	}
	rows, _, errs := n.desktopWorkspace().Workspaces()
	if len(rows) != 4 || len(errs) != 0 {
		t.Fatalf("native projects should replace inferred folder rows: %+v, %+v", rows, errs)
	}
}
