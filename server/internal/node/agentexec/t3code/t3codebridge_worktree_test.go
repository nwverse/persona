package t3code

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/rpc"
)

// t3codeThreadsTable is the orchestration_v2_projection_threads table in T3 Code's statev2.sqlite.
const t3codeThreadsTable = `CREATE TABLE orchestration_v2_projection_threads (
  thread_id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  title TEXT NOT NULL,
  status TEXT NOT NULL,
  deleted_at TEXT,
  updated_at TEXT NOT NULL,
  payload_json TEXT NOT NULL
);`

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Persona Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Persona Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

// initGitRepoWithWorktree creates a main Git repository and an external linked worktree outside the main repo root.
func initGitRepoWithWorktree(t *testing.T) (mainRoot, wtRoot string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	base := t.TempDir()
	mainRoot = filepath.Join(base, "repo-main")
	if err := os.MkdirAll(mainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRoot, "init")
	if err := os.WriteFile(filepath.Join(mainRoot, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRoot, "add", "README.md")
	runGit(t, mainRoot, "commit", "-m", "initial")

	wtRoot = filepath.Join(base, "task-42276-wt")
	runGit(t, mainRoot, "worktree", "add", "-b", "task/42276", wtRoot)
	if resolved, err := localpath.EvalPathLinks(mainRoot); err == nil {
		mainRoot = filepath.Clean(resolved)
	}
	if resolved, err := localpath.EvalPathLinks(wtRoot); err == nil {
		wtRoot = filepath.Clean(resolved)
	}
	return mainRoot, wtRoot
}

func insertProjectionThread(t *testing.T, db, threadID, projectID, worktreePath string, deleted bool) {
	t.Helper()
	payloadObj := map[string]any{"threadId": threadID, "projectId": projectID, "worktreePath": nil}
	if worktreePath != "" {
		payloadObj["worktreePath"] = worktreePath
	}
	raw, _ := json.Marshal(payloadObj)
	deletedSQL := "NULL"
	if deleted {
		deletedSQL = "'2026-12-26T00:00:00.000Z'"
	}
	sql := fmt.Sprintf(
		`INSERT INTO orchestration_v2_projection_threads (thread_id, project_id, title, status, deleted_at, updated_at, payload_json) VALUES ('%s', '%s', 't', 'idle', %s, '2026-12-26T00:00:00.000Z', '%s');`,
		threadID, projectID, deletedSQL, strings.ReplaceAll(string(raw), "'", "''"),
	)
	sqliteWrite(t, db, sql)
}

func TestT3CodeResolvesLinkedWorktreeAndSymlinks(t *testing.T) {
	mainRoot, wtRoot := initGitRepoWithWorktree(t)
	wtSub := filepath.Join(wtRoot, "nested", "pkg")
	if err := os.MkdirAll(wtSub, 0o755); err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()

	// Also create a second Git repo not registered as a T3 project, with its own worktree.
	unregMain, unregWt := initGitRepoWithWorktree(t)
	_ = unregMain

	b := newT3CodeBridge(nil, nil, t.Logf)
	b.projects = map[string]t3codeProject{
		"proj-main": {ID: "proj-main", Title: "Main App", WorkspaceRoot: mainRoot},
	}

	ctx := context.Background()

	// Direct main repo path and subdirectory match directly with empty worktreePath.
	if p, wt, ok := b.resolveWorkspace(ctx, mainRoot); !ok || p.ID != "proj-main" || wt != "" {
		t.Fatalf("mainRoot resolved (%+v, %q, %v), want (proj-main, \"\", true)", p, wt, ok)
	}
	mainSub := filepath.Join(mainRoot, "sub")
	if err := os.MkdirAll(mainSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if p, wt, ok := b.resolveWorkspace(ctx, mainSub); !ok || p.ID != "proj-main" || wt != "" {
		t.Fatalf("mainSub resolved (%+v, %q, %v), want (proj-main, \"\", true)", p, wt, ok)
	}

	// External linked worktree root and subdirectory resolve to proj-main and wtRoot.
	if p, wt, ok := b.resolveWorkspace(ctx, wtRoot); !ok || p.ID != "proj-main" || wt != wtRoot {
		t.Fatalf("wtRoot resolved (%+v, %q, %v), want (proj-main, %q, true)", p, wt, ok, wtRoot)
	}
	if p, wt, ok := b.resolveWorkspace(ctx, wtSub); !ok || p.ID != "proj-main" || wt != wtRoot {
		t.Fatalf("wtSub resolved (%+v, %q, %v), want (proj-main, %q, true)", p, wt, ok, wtRoot)
	}

	// Non-Git directory and worktree of an unregistered Git repo remain rejected.
	if _, _, ok := b.resolveWorkspace(ctx, otherDir); ok {
		t.Fatalf("non-git dir %q unexpectedly resolved", otherDir)
	}
	if _, _, ok := b.resolveWorkspace(ctx, unregWt); ok {
		t.Fatalf("unregistered repo worktree %q unexpectedly resolved", unregWt)
	}

	// Symlinked project root and symlinked worktree path resolve cleanly (non-Windows).
	if runtime.GOOS != "windows" {
		linkBase := t.TempDir()
		mainLink := filepath.Join(linkBase, "main-link")
		wtLink := filepath.Join(linkBase, "wt-link")
		if err := os.Symlink(mainRoot, mainLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(wtRoot, wtLink); err != nil {
			t.Fatal(err)
		}
		b.projects["proj-main"] = t3codeProject{ID: "proj-main", Title: "Main App", WorkspaceRoot: mainLink}

		if p, wt, ok := b.resolveWorkspace(ctx, mainRoot); !ok || p.ID != "proj-main" || wt != "" {
			t.Fatalf("symlinked project root / real mainRoot resolved (%+v, %q, %v), want (proj-main, \"\", true)", p, wt, ok)
		}
		if p, wt, ok := b.resolveWorkspace(ctx, wtLink); !ok || p.ID != "proj-main" || wt != wtRoot {
			t.Fatalf("symlinked worktree resolved (%+v, %q, %v), want (proj-main, %q, true)", p, wt, ok, wtRoot)
		}
	}
}

func TestT3CodeStartsInLinkedWorktreeAcrossLaunchPaths(t *testing.T) {
	mainRoot, wtRoot := initGitRepoWithWorktree(t)
	wtSub := filepath.Join(wtRoot, "pkg")
	if err := os.MkdirAll(wtSub, 0o755); err != nil {
		t.Fatal(err)
	}

	newEnv := func(t *testing.T) (*fakeT3Code, *t3codeBridge) {
		t.Helper()
		f := newFakeT3Code(t)
		f.projects = []map[string]any{
			{"id": "proj-main", "title": "Main App", "workspaceRoot": mainRoot},
		}
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)
		return f, b
	}

	t.Run("default mode uses full-access t3_thread_launch with existing_worktree and sets cwd", func(t *testing.T) {
		f, b := newEnv(t)
		row, err := t3codeStartRow(t, b, map[string]any{"cwd": wtSub, "launcher": "claude", "prompt": "Fix worktree bug"})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		if row["cwd"] != wtRoot {
			t.Errorf("row cwd = %v, want %q", row["cwd"], wtRoot)
		}
		if row["space_id"] != mainRoot {
			t.Errorf("row space_id = %v, want %q", row["space_id"], mainRoot)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		wantWS := []string{"full proj-main existing_worktree " + wtRoot}
		if !slices.Equal(f.workspaceStrategies, wantWS) {
			t.Errorf("workspaceStrategies = %q, want %q", f.workspaceStrategies, wantWS)
		}
		if len(f.starts) != 0 {
			t.Errorf("CLI starts = %q, want none for linked worktree", f.starts)
		}
		if len(f.full) != 0 {
			t.Errorf("full-access sessions left = %d, want 0", len(f.full))
		}
	})

	t.Run("approval-required uses bridge MCP session with existing_worktree", func(t *testing.T) {
		f, b := newEnv(t)
		row, err := t3codeStartRow(t, b, map[string]any{"cwd": wtRoot, "launcher": "claude", "permission_mode": "default", "prompt": "Check diff"})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		if row["cwd"] != wtRoot {
			t.Errorf("row cwd = %v, want %q", row["cwd"], wtRoot)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		wantWS := []string{"mcp proj-main existing_worktree " + wtRoot}
		if !slices.Equal(f.workspaceStrategies, wantWS) {
			t.Errorf("workspaceStrategies = %q, want %q", f.workspaceStrategies, wantWS)
		}
	})

	t.Run("pictures launch carries existing_worktree", func(t *testing.T) {
		f, b := newEnv(t)
		png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
		row, err := t3codeStartRow(t, b, map[string]any{
			"cwd":      wtRoot,
			"launcher": "codex",
			"prompt":   "Inspect screenshot",
			"images":   []map[string]any{{"mime": "image/png", "data": png}},
		})
		if err != nil {
			t.Fatalf("start with pictures: %v", err)
		}
		if row["cwd"] != wtRoot {
			t.Errorf("row cwd = %v, want %q", row["cwd"], wtRoot)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		wantWS := []string{"full proj-main existing_worktree " + wtRoot}
		if !slices.Equal(f.workspaceStrategies, wantWS) {
			t.Errorf("workspaceStrategies = %q, want %q", f.workspaceStrategies, wantWS)
		}
	})

	t.Run("waiting session preserves worktree cwd before and at first message", func(t *testing.T) {
		f, b := newEnv(t)
		rawStart, _ := json.Marshal(map[string]any{"cwd": wtSub, "launcher": "claude"})
		res, err := b.request(context.Background(), "session.start", rawStart)
		if err != nil {
			t.Fatalf("openWaiting: %v", err)
		}
		row := res.(map[string]any)["session"].(map[string]any)
		sid, _ := row["session_id"].(string)
		if !strings.HasPrefix(sid, t3codeWaitingPrefix) {
			t.Fatalf("waiting session_id = %q, want prefix %q", sid, t3codeWaitingPrefix)
		}
		if row["cwd"] != wtRoot {
			t.Errorf("waiting row cwd = %v, want %q", row["cwd"], wtRoot)
		}
		if row["space_id"] != mainRoot {
			t.Errorf("waiting row space_id = %v, want %q", row["space_id"], mainRoot)
		}
		rawSend, _ := json.Marshal(map[string]any{"session_id": sid, "text": "Start work in worktree"})
		if _, err := b.request(context.Background(), "session.send", rawSend); err != nil {
			t.Fatalf("firstMessage: %v", err)
		}
		f.mu.Lock()
		wantWS := []string{"full proj-main existing_worktree " + wtRoot}
		gotWS := slices.Clone(f.workspaceStrategies)
		f.mu.Unlock()
		if !slices.Equal(gotWS, wantWS) {
			t.Errorf("workspaceStrategies = %q, want %q", gotWS, wantWS)
		}
		b.mu.Lock()
		w := b.waiting[sid]
		startedRow := w.rowLocked(sid)
		b.mu.Unlock()
		if startedRow["cwd"] != wtRoot {
			t.Errorf("started waiting row cwd = %v, want %q", startedRow["cwd"], wtRoot)
		}
	})

	t.Run("direct project directory keeps CLI path without workspaceStrategy", func(t *testing.T) {
		f, b := newEnv(t)
		row, err := t3codeStartRow(t, b, map[string]any{"cwd": mainRoot, "launcher": "claude", "prompt": "Direct start"})
		if err != nil {
			t.Fatalf("direct start: %v", err)
		}
		if row["cwd"] != mainRoot {
			t.Errorf("row cwd = %v, want %q", row["cwd"], mainRoot)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.workspaceStrategies) != 0 {
			t.Errorf("workspaceStrategies = %q, want none for mainRoot", f.workspaceStrategies)
		}
		if len(f.starts) != 1 {
			t.Errorf("CLI starts = %q, want 1", f.starts)
		}
	})
}

func TestT3CodeRefusesLinkedWorktreeWhenServerLacksWorkspaceStrategy(t *testing.T) {
	mainRoot, wtRoot := initGitRepoWithWorktree(t)
	f := newFakeT3Code(t)
	f.noWorkspaceStrategy = true
	f.projects = []map[string]any{
		{"id": "proj-main", "title": "Main App", "workspaceRoot": mainRoot},
	}
	useFakeT3Code(t, f)
	b := t3codeTestBridge(t, f)
	if b.workspaceAtLaunch {
		t.Fatal("workspaceAtLaunch = true on older server without workspaceStrategy")
	}

	checkRefusal := func(name string, params map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(params)
		_, err := b.request(context.Background(), "session.start", raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "unsupported" {
			t.Fatalf("%s: err = %v, want rpc.Error{Code: unsupported}", name, err)
		}
		if !strings.Contains(re.Message, "workspaceStrategy") {
			t.Errorf("%s: message = %q, want mention of workspaceStrategy", name, re.Message)
		}
	}

	checkRefusal("prompt start", map[string]any{"cwd": wtRoot, "prompt": "Do work"})
	checkRefusal("waiting session", map[string]any{"cwd": wtRoot})

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.launches) != 0 || len(f.starts) != 0 || len(f.workspaceStrategies) != 0 {
		t.Errorf("older server unexpectedly launched: launches=%q starts=%q ws=%q", f.launches, f.starts, f.workspaceStrategies)
	}
}

func TestT3CodeRefreshReflectsWorktreePathFromStateDB(t *testing.T) {
	sqlite3WithJSON(t)
	mainRoot, wtRoot := initGitRepoWithWorktree(t)

	f := newFakeT3Code(t)
	f.projects = []map[string]any{
		{"id": "proj-main", "title": "Main App", "workspaceRoot": mainRoot},
	}
	f.threads = []map[string]any{
		{
			"threadId": "thr-wt", "projectId": "proj-main", "title": "Worktree task",
			"status": "idle", "providerInstanceId": "claudeAgent", "model": "claude-sonnet",
			"runtimeMode": "full-access", "interactionMode": "default", "itemCount": 1,
			"updatedAt": "2026-12-26T10:00:00.000Z",
		},
		{
			"threadId": "thr-main", "projectId": "proj-main", "title": "Main task",
			"status": "idle", "providerInstanceId": "claudeAgent", "model": "claude-sonnet",
			"runtimeMode": "full-access", "interactionMode": "default", "itemCount": 1,
			"updatedAt": "2026-12-26T10:00:00.000Z",
		},
	}

	h := startBridgeHost(t, f, nil)
	st, ok := t3codeServerOf(t3codeHome())
	if !ok {
		t.Fatal("fake T3 Code server state not found")
	}
	sqliteWrite(t, st.stateDB, t3codeThreadsTable)
	insertProjectionThread(t, st.stateDB, "thr-wt", "proj-main", wtRoot, false)
	insertProjectionThread(t, st.stateDB, "thr-main", "proj-main", "", false)
	insertProjectionThread(t, st.stateDB, "thr-deleted", "proj-main", "/tmp/deleted-wt", true)

	// Wait for the bridge's initial refresh, then bump updatedAt so refresh re-queries statev2.sqlite.
	waitFor(t, "initial threads listed", func() bool {
		_, ok := h.sessions()["t3code-thr-wt"]
		return ok
	})
	f.mu.Lock()
	f.threads[0]["updatedAt"] = "2026-12-26T10:01:00.000Z"
	f.mu.Unlock()

	waitFor(t, "thr-wt cwd updated from statev2.sqlite", func() bool {
		row, ok := h.sessions()["t3code-thr-wt"]
		return ok && row.Cwd == wtRoot
	})

	rows := h.sessions()
	wtRow := rows["t3code-thr-wt"]
	if wtRow.Cwd != wtRoot {
		t.Errorf("thr-wt Cwd = %q, want %q", wtRow.Cwd, wtRoot)
	}
	if wtRow.SpaceID != mainRoot {
		t.Errorf("thr-wt SpaceID = %q, want %q", wtRow.SpaceID, mainRoot)
	}

	mainRow, ok := rows["t3code-thr-main"]
	if !ok {
		t.Fatal("thr-main missing from bridge rows")
	}
	if mainRow.Cwd != mainRoot {
		t.Errorf("thr-main Cwd = %q, want fallback %q", mainRow.Cwd, mainRoot)
	}

	// Launching in the linked worktree also preserves cwd across refresh via remembered worktrees even before
	// statev2.sqlite carries a projection row for the new thread.
	startRes, err := h.call(t, "session.start", map[string]any{
		"cwd":      wtRoot,
		"launcher": "claude",
		"prompt":   "Run in linked worktree",
	})
	if err != nil {
		t.Fatalf("session.start via host: %v", err)
	}
	var started struct {
		Session struct {
			SessionID string `json:"session_id"`
			Cwd       string `json:"cwd"`
			SpaceID   string `json:"space_id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(startRes, &started); err != nil {
		t.Fatalf("unmarshal session.start: %v", err)
	}
	if started.Session.Cwd != wtRoot || started.Session.SpaceID != mainRoot {
		t.Fatalf("started session = %+v, want cwd=%q space_id=%q", started.Session, wtRoot, mainRoot)
	}
	f.mu.Lock()
	f.threads = append(f.threads, map[string]any{
		"threadId": t3codeFakeLaunched, "projectId": "proj-main", "title": "Run in linked worktree",
		"status": "running", "providerInstanceId": "claudeAgent", "model": "claude-sonnet",
		"runtimeMode": "full-access", "interactionMode": "default", "itemCount": 1,
		"updatedAt": "2026-12-26T10:02:00.000Z",
	})
	f.mu.Unlock()
	waitFor(t, "launched worktree thread retains cwd on refresh", func() bool {
		row, ok := h.sessions()[started.Session.SessionID]
		return ok && row.Cwd == wtRoot && row.SpaceID == mainRoot
	})
}

func TestT3CodeThreadWorktreesFallsBackSafelyWhenStateDBUnreadable(t *testing.T) {
	var logs []string
	b := newT3CodeBridge(nil, nil, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	b.stateDB = filepath.Join(t.TempDir(), "missing.sqlite")
	threads := []t3codeThreadListed{{ThreadID: "thr-1", UpdatedAt: "2026-12-26T10:00:00Z"}}
	if got := b.threadWorktrees(context.Background(), threads); len(got) != 0 {
		t.Fatalf("missing db returned %v, want empty", got)
	}
	// Repeat with same key and with a new key: error should be logged only once.
	_ = b.threadWorktrees(context.Background(), threads)
	threads[0].UpdatedAt = "2026-12-26T10:01:00Z"
	_ = b.threadWorktrees(context.Background(), threads)
	if len(logs) != 1 {
		t.Errorf("logs = %d (%q), want logged once", len(logs), logs)
	}
}
