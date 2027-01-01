//go:build windows && (!node_shard || node_codex)

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexAssistantWindowsExtendedLengthRolloutPath(t *testing.T) {
	n := codexTestNode(t)
	resetCodexPool(n)
	home := nodeassistant.ScopePath(t.TempDir())
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}, LegacyHome: home})

	asstDir := identity.AssistantDir(n.home)
	if err := os.MkdirAll(asstDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const threadID = "01961234-5678-7000-8000-000000000010"
	rollout := filepath.Join(home, "sessions", "2026", "12", "14", "rollout-2026-12-14T10-00-00-"+threadID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	verbatimRollout := `\\?\` + rollout
	verbatimCwd := `\\?\` + asstDir
	metaLine := fmt.Sprintf(`{"timestamp":"2026-12-14T10:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"persona","source":"vscode"}}`+"\n", threadID, verbatimCwd)
	if err := os.WriteFile(rollout, []byte(metaLine), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pure path predicates live in agentexec/codex/codexhome/win_extended_path_windows_test.go.
	// Registering the assistant thread directly from an app-server \\?\ path succeeds and strips the prefix.
	sid := n.codexPool.RegisterAssistant(home, threadID, verbatimRollout)
	if sid != threadID {
		t.Fatalf("registerCodexAssistant returned %q, want %q", sid, threadID)
	}
	if src, ok := n.codexPool.Source(sid); !ok || src.Path() != rollout {
		t.Fatalf("registered source = %+v (ok=%v), want path %q", src, ok, rollout)
	}

	// Simulate state_5.sqlite reporting \\?\... on a subsequent registerCodexAppThreads pass.
	seedCodexAppRows(home, map[string]appdb.Thread{threadID: {ID: threadID, RolloutPath: verbatimRollout, Cwd: verbatimCwd, Originator: "persona", Source: "vscode"}}, nil, nil)
	t.Cleanup(func() { appdb.StateRows.Invalidate(home) })

	n.registerCodexAppThreads(home, nil)
	if src, ok := n.codexPool.Source(sid); !ok || src.Path() != rollout {
		t.Fatalf("after registerCodexAppThreads, source = %+v (ok=%v), want path %q", src, ok, rollout)
	}

	// The driver tests cover stale registry paths. Exercise the same file through
	// assistant resume and the list with its verbatim spelling.
	if gotID := n.codexPool.RegisterCanonical(home, threadID, rollout); gotID != sid {
		t.Fatalf("registerCanonicalCodex id = %q, want %q", gotID, sid)
	}
	if src, _ := n.codexPool.Source(sid); src.Path() != rollout {
		t.Fatalf("registerCanonicalCodex failed to heal verbatim path: got %q, want %q", src.Path(), rollout)
	}

	resumed, ok := n.codexAssistantResumeSource(sid, nil)
	if !ok || resumed.Path() != rollout {
		t.Fatalf("codexAssistantResumeSource = (%+v, %v), want path %q", resumed, ok, rollout)
	}

	listed, visible := n.listedCodexSource(sid, codexdaemon.NewSource(home, threadID, verbatimRollout), newListRound().codex)
	if !visible || listed.Path() != rollout {
		t.Fatalf("listedCodexSource = (%+v, %v), want visible path %q", listed, visible, rollout)
	}

	if cwd := n.verifiedCodexAssistantDir(sid, resumed, nil, nil); cwd != filepath.Clean(asstDir) {
		t.Fatalf("verifiedCodexAssistantDir = %q, want %q", cwd, filepath.Clean(asstDir))
	}
}
