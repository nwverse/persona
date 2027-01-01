package sessionops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDesktopWorkspacesKeepRuntimeCatalog(t *testing.T) {
	n := startNodeWith(t, nil, nil)
	n.engine = proto.EnginePaseo
	configureWorkspaceNode(t, n)
	dir := physicalPath(t, t.TempDir())
	writeDesktopJSON(t, filepath.Join(n.codexHome, ".codex-global-state.json"), map[string]any{
		"local-projects": map[string]any{"desktop": map[string]any{"name": "Desktop project", "rootPaths": []string{dir}}},
	})
	if got := listWorkspaceResponse(t, n); len(got.Workspaces) != 1 {
		t.Fatalf("desktop catalog while the runtime is away: %+v", got)
	}
	peer, conn := dialWorkspaceRuntime(t, n.socket)
	defer conn.Close()
	if err := peer.Notify("runtime.workspaces", map[string]any{"workspaces": []any{
		map[string]any{"workspace_id": "wks_main", "title": "Runtime project", "cwd": dir, "kind": "checkout",
			"space_id": "prj_1", "space_name": "Runtime project", "repo_root": dir},
	}}); err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, "desktop and runtime catalogs", func() bool { return len(listWorkspaceResponse(t, n).Workspaces) == 2 })
	got := listWorkspaceResponse(t, n)
	var runtimeRow, desktopRow *proto.Workspace
	for i := range got.Workspaces {
		row := &got.Workspaces[i]
		switch {
		case row.SourceID == "wks_main":
			runtimeRow = row
		case row.Source == "codex_app" && row.Title == "Desktop project" && row.Cwd == dir:
			desktopRow = row
		}
	}
	if runtimeRow == nil || runtimeRow.Source != proto.EnginePaseo || runtimeRow.ProjectID != "prj_1" {
		t.Fatalf("runtime project lost its identity: %+v", got)
	}
	if desktopRow == nil {
		t.Fatalf("runtime catalog hid the desktop project in the same directory: %+v", got)
	}
}

func TestClaudeDesktopCatalogAndRowsShareOriginalProject(t *testing.T) {
	sidA := "0d000000-0000-4000-8000-00000000000a"
	sidB := "0d000000-0000-4000-8000-00000000000b"
	_, desktop := useIntegrationDesktopDirs(t)
	var original, running string
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(dataDir string) {
		home := filepath.Dir(dataDir)
		original, running = filepath.Join(home, "app"), filepath.Join(home, "worktree")
		for _, dir := range []string{original, running} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		entry := filepath.Join(desktop, "claude-code-sessions", "account", "org", "local_"+sidA+".json")
		writeDesktopJSON(t, entry, map[string]any{"sessionId": "local_" + sidA, "cliSessionId": sidA,
			"title": "Saved title", "cwd": running, "originCwd": original})
		writeDesktopJSON(t, filepath.Join(filepath.Dir(entry), "local_"+sidB+".json"), map[string]any{
			"cliSessionId": sidB, "isArchived": true, "cwd": filepath.Join(home, "archived")})
		writeIntegrationTranscript(t, home, running, sidA,
			`{"type":"user","uuid":"u1","cwd":`+strconvQuote(running)+`,"entrypoint":"claude-desktop","message":{"role":"user","content":"Check this project"}}`,
			`{"type":"custom-title","customTitle":"Transcript title"}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Ready"}]}}`)
		saved[sidA] = recordtest.Row{Launcher: "claude", Cwd: running}
	})
	home := os.Getenv("HOME")
	configureWorkspaceNode(t, n)

	catalog := listWorkspaceResponse(t, n)
	if len(catalog.Workspaces) != 1 {
		t.Fatalf("Claude catalog = %+v", catalog)
	}
	for _, sourceErr := range catalog.Errors {
		if sourceErr.Source == proto.SourceClaudeDesktop {
			t.Fatalf("Claude desktop source failed: %+v", catalog.Errors)
		}
	}
	workspace := catalog.Workspaces[0]
	realOriginal := physicalPath(t, original)
	wantSpaceID := "codex-project:" + realOriginal
	if workspace.Source != proto.SourceClaudeDesktop || workspace.SourceID != wantSpaceID ||
		workspace.Cwd != realOriginal || workspace.Title != "app" || !workspace.Available {
		t.Fatalf("Claude project = %+v, want space %q", workspace, wantSpaceID)
	}
	offline := sessionRows(t, n)[sidA]
	if offline.SpaceID != workspace.SourceID || offline.SpaceKind != workspace.Source || offline.SourceKind != proto.SourceClaudeDesktop ||
		offline.RepoRoot != realOriginal || offline.Cwd != running || offline.Title != "Transcript title" || offline.SessionID != sidA {
		t.Fatalf("offline desktop identity = %+v", offline)
	}

	writeLiveClaudeSession(t, home, sidA, running)
	var live proto.Session
	var liveRows []proto.Session
	awaitCondition(t, "live desktop row", func() bool {
		liveRows = sessionList(t, n)
		for _, row := range liveRows {
			if row.SessionID == sidA {
				live = row
			}
		}
		return live.Status == proto.StatusWorking && live.SpaceID != ""
	})
	liveCount := 0
	for _, row := range liveRows {
		if row.SessionID == sidA {
			liveCount++
		}
	}
	if liveCount != 1 {
		t.Fatalf("live desktop rows for %s = %+v", sidA, liveRows)
	}
	if live.SpaceID != offline.SpaceID || live.RepoRoot != offline.RepoRoot || live.Cwd != running ||
		live.Title != "Transcript title" || live.Status != proto.StatusWorking {
		t.Fatalf("live desktop placement = %+v", live)
	}
}

func configureWorkspaceNode(t *testing.T, n *testNode) {
	t.Helper()
	n.must("node.configure", map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{
		"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false,
	}})
	if n.engine != "" {
		n.must("engine.use", map[string]any{"engine": n.engine})
	}
}

func listWorkspaceResponse(t *testing.T, n *testNode) proto.WorkspacesResponse {
	t.Helper()
	reply := n.call("workspaces.list", map[string]any{})
	if reply.result == "" {
		t.Fatalf("workspaces.list: %+v", reply)
	}
	var got proto.WorkspacesResponse
	if err := json.Unmarshal([]byte(reply.result), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func sessionRows(t *testing.T, n *testNode) map[string]proto.Session {
	t.Helper()
	rows := sessionList(t, n)
	byID := make(map[string]proto.Session, len(rows))
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	return byID
}

func sessionList(t *testing.T, n *testNode) []proto.Session {
	t.Helper()
	reply := n.call("sessions.list", map[string]any{"refresh": true})
	if reply.result == "" {
		t.Fatalf("sessions.list: %+v", reply)
	}
	var got struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(reply.result), &got); err != nil {
		t.Fatal(err)
	}
	return got.Sessions
}

func dialWorkspaceRuntime(t *testing.T, path string) (*rpc.Peer, net.Conn) {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	peer := rpc.New("workspace-test-runtime", conn)
	peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = peer.Serve(ctx, conn)
	}()
	t.Cleanup(func() {
		cancel()
		_ = conn.Close()
		<-done
	})
	var reply map[string]any
	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	if err := peer.Call(callCtx, "runtime.hello", map[string]any{
		"runtime": "paseo", "name": "Paseo", "version": "test",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "rename": true, "close": true, "workspaces": true},
	}, &reply); err != nil {
		t.Fatal(err)
	}
	return peer, conn
}

func useIntegrationDesktopDirs(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	first, second := filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")
	t.Cleanup(claudedesktop.OverrideDirsForTest(func(string) []string { return []string{first, second} }))
	return first, second
}

func writeDesktopJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

var integrationProjectSlug = regexp.MustCompile(`[^A-Za-z0-9]`)

func writeIntegrationTranscript(t *testing.T, home, cwd, id string, lines ...string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", integrationProjectSlug.ReplaceAllString(cwd, "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeLiveClaudeSession(t *testing.T, home, id, cwd string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	procStart := ""
	if mark := procinfo.StartMark(os.Getpid()); mark != "" {
		_, procStart, _ = strings.Cut(mark, ":")
	}
	writeDesktopJSON(t, filepath.Join(dir, fmt.Sprintf("%d.json", os.Getpid())), map[string]any{
		"sessionId": id, "entrypoint": "claude-desktop", "cwd": cwd, "kind": "interactive",
		"status": "busy", "procStart": procStart,
	})
}

func physicalPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func strconvQuote(value string) string {
	body, _ := json.Marshal(value)
	return string(body)
}
