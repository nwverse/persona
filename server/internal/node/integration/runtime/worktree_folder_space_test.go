//go:build !windows

package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func createGitMainAndExternalWorktree(t *testing.T, branch string) (mainDir, wtDir string) {
	t.Helper()
	root := t.TempDir()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("eval temp dir symlinks: %v", err)
	}
	mainDir = filepath.Join(realRoot, "repos", "app")
	wtDir = filepath.Join(realRoot, "workspace", "task-wt-1")
	wtGitDir := filepath.Join(mainDir, ".git", "worktrees", "task-wt-1")
	for _, dir := range []string{wtGitDir, wtDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(mainDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatalf("write main HEAD: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o600); err != nil {
		t.Fatalf("write worktree HEAD: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatalf("write commondir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "gitdir"), []byte(filepath.Join(wtDir, ".git")+"\n"), 0o600); err != nil {
		t.Fatalf("write gitdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write worktree .git: %v", err)
	}
	return mainDir, wtDir
}

func startFakeWorktreeHerdr(t *testing.T, sockPath string, snap map[string]any) {
	t.Helper()
	ln, err := herdr.Listen(sockPath)
	if err != nil {
		t.Fatalf("herdr.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     string `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				reply := map[string]any{"id": req.ID, "result": map[string]any{}}
				if req.Method == "session.snapshot" {
					reply["result"] = map[string]any{"snapshot": snap}
				}
				raw, _ := json.Marshal(reply)
				_, _ = c.Write(append(raw, '\n'))
			}(conn)
		}
	}()
}

func TestWorktreeFolderSpace(t *testing.T) {
	const (
		branch          = "feature/task-1"
		mainSID         = runtimeextras.AgyDesktopPrefix + "11111111-2222-4333-8444-555555555555"
		wtSID           = runtimeextras.AgyDesktopPrefix + "22222222-3333-4444-8555-666666666666"
		wtEmptySpaceSID = runtimeextras.AgyDesktopPrefix + "33333333-4444-4555-8666-777777777777"
		subSID          = runtimeextras.AgyDesktopPrefix + "44444444-5555-4666-8777-888888888888"
		projSpace       = "codex-project:"
	)

	type scenarioOpts struct {
		withHerdrWorktreeWS bool
		presetGitPlace      bool
	}
	type scenarioResult struct {
		sessions map[string]proto.Session
		mainDir  string
		wtDir    string
		subDir   string
	}

	runScenario := func(t *testing.T, opts scenarioOpts) scenarioResult {
		t.Helper()
		mainDir, wtDir := createGitMainAndExternalWorktree(t, branch)
		subDir := filepath.Join(mainDir, "packages", "ui")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("mkdir main subdir: %v", err)
		}
		home := t.TempDir()
		sockDir, err := os.MkdirTemp("/tmp", "pwt-")
		if err != nil {
			t.Fatalf("mkdirtemp sockdir: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		herdrSock := filepath.Join(sockDir, "h.sock")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("PERSONA_HOME", "")
		t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
		t.Setenv("HERDR_SOCKET_PATH", herdrSock)
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", t.TempDir())
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
		if err := os.MkdirAll(filepath.Join(home, ".persona"), 0o700); err != nil {
			t.Fatalf("mkdir data dir: %v", err)
		}

		if opts.withHerdrWorktreeWS {
			startFakeWorktreeHerdr(t, herdrSock, map[string]any{
				"workspaces": []any{
					map[string]any{"workspace_id": "w5", "label": "wt-ws", "number": 5, "cwd": wtDir},
				},
				"tabs":   []any{map[string]any{"tab_id": "w5:t1", "workspace_id": "w5", "label": "shell", "number": 1}},
				"panes":  []any{map[string]any{"pane_id": "w5:p1", "tab_id": "w5:t1", "workspace_id": "w5", "cwd": wtDir}},
				"agents": []any{},
			})
		}

		cfg := node.LocalConfig{
			DataDir:     filepath.Join(home, ".persona"),
			AttachPath:  filepath.Join(sockDir, "a.sock"),
			HookPath:    filepath.Join(sockDir, "k.sock"),
			RuntimePath: filepath.Join(sockDir, "r.sock"),
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		transport, err := node.OpenResidentTransport(ctx, cfg)
		if err != nil {
			t.Fatalf("open resident transport: %v", err)
		}
		defer transport.Close()

		registry := &agentexec.Registry{}
		if err := agentexec.RegisterBuiltins(registry); err != nil {
			t.Fatalf("register builtins: %v", err)
		}
		rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
		rh.SetDriverRegistry(registry)

		hubConn, nodeConn := net.Pipe()
		extra := make(chan net.Conn, 1)
		extra <- nodeConn
		doneAttach := make(chan struct{})
		go func() {
			defer close(doneAttach)
			_ = node.AttachWithTransport(ctx, func() (*node.Node, error) {
				n, err := node.New("test")
				if err == nil {
					n.SetDriverRegistry(registry)
				}
				return n, err
			}, extra, rh, transport)
		}()

		hub := rpc.New("hub", hubConn)
		hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			return map[string]any{}, nil
		}
		doneHub := make(chan struct{})
		go func() {
			defer close(doneHub)
			_ = hub.Serve(ctx, hubConn)
		}()
		defer func() {
			cancel()
			_ = hubConn.Close()
			_ = nodeConn.Close()
			transport.Close()
			select {
			case <-doneAttach:
			case <-time.After(5 * time.Second):
			}
			select {
			case <-doneHub:
			case <-time.After(5 * time.Second):
			}
		}()

		callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
		var bindReply map[string]any
		if err := hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &bindReply); err != nil {
			callCancel()
			t.Fatalf("bind node: %v", err)
		}
		callCancel()

		rtConn := dialRuntimeSocket(t, cfg.RuntimePath)
		defer rtConn.Close()
		rtPeer := rpc.New("agy-desktop-runtime", rtConn)
		rtPeer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		}
		go func() { _ = rtPeer.Serve(ctx, rtConn) }()

		hello := map[string]any{
			"runtime": runtimeextras.AgyDesktopRuntimeID,
			"agent":   runtimeextras.AgyDesktopRuntimeID,
			"name":    runtimeextras.AgyDesktopStandIn,
			"caps":    map[string]any{"read": true},
		}
		callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
		var helloReply map[string]any
		if err := rtPeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
			callCancel()
			t.Fatalf("runtime.hello: %v", err)
		}
		callCancel()

		now := time.Now().UTC().Format(time.RFC3339Nano)
		mainRow := map[string]any{
			"session_id": mainSID,
			"agent":      runtimeextras.AgyDesktopRuntimeID,
			"title":      "Main repo session",
			"cwd":        mainDir,
			"space_id":   mainDir,
			"space_name": filepath.Base(mainDir),
			"status":     proto.StatusIdle,
			"updated_at": now,
		}
		wtRow := map[string]any{
			"session_id": wtSID,
			"agent":      runtimeextras.AgyDesktopRuntimeID,
			"title":      "External worktree session",
			"cwd":        wtDir,
			"space_id":   wtDir,
			"space_name": filepath.Base(wtDir),
			"status":     proto.StatusIdle,
			"updated_at": now,
		}
		subRow := map[string]any{
			"session_id": subSID,
			"agent":      runtimeextras.AgyDesktopRuntimeID,
			"title":      "Main checkout subdirectory session",
			"cwd":        subDir,
			"space_id":   subDir,
			"space_name": filepath.Base(subDir),
			"status":     proto.StatusIdle,
			"updated_at": now,
		}
		sessionRows := []map[string]any{mainRow, wtRow, subRow}
		if opts.presetGitPlace {
			mainRow["repo_root"] = mainDir
			mainRow["worktree"] = mainDir
			wtRow["repo_root"] = mainDir
			wtRow["worktree"] = wtDir
			subRow["repo_root"] = mainDir
			subRow["worktree"] = mainDir
			sessionRows = append(sessionRows, map[string]any{
				"session_id": wtEmptySpaceSID,
				"agent":      runtimeextras.AgyDesktopRuntimeID,
				"title":      "External worktree session without space_id",
				"cwd":        wtDir,
				"repo_root":  mainDir,
				"worktree":   wtDir,
				"status":     proto.StatusIdle,
				"updated_at": now,
			})
		}
		if err := rtPeer.Notify("runtime.sessions", map[string]any{
			"sessions": sessionRows,
		}); err != nil {
			t.Fatalf("runtime.sessions: %v", err)
		}

		var got map[string]proto.Session
		waitFor(t, "desktop sessions with populated git place", func() bool {
			c, cCancel := context.WithTimeout(ctx, 5*time.Second)
			defer cCancel()
			var out struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := hub.Call(c, "sessions.list", map[string]any{}, &out); err != nil {
				return false
			}
			byID := make(map[string]proto.Session, len(out.Sessions))
			for _, s := range out.Sessions {
				byID[s.SessionID] = s
			}
			m, okM := byID[mainSID]
			w, okW := byID[wtSID]
			sub, okSub := byID[subSID]
			if !okM || !okW || !okSub || m.RepoRoot == "" || w.RepoRoot == "" || w.Worktree == "" || sub.RepoRoot == "" || sub.Worktree == "" {
				return false
			}
			if opts.presetGitPlace {
				we, okWE := byID[wtEmptySpaceSID]
				if !okWE || we.RepoRoot == "" || we.Worktree == "" {
					return false
				}
			}
			got = byID
			return true
		})

		m := got[mainSID]
		w := got[wtSID]
		sub := got[subSID]
		if m.RepoRoot != mainDir || m.Worktree != mainDir || m.Branch != "main" {
			t.Fatalf("main git place = (root=%q, wt=%q, branch=%q), want (%q, %q, %q)",
				m.RepoRoot, m.Worktree, m.Branch, mainDir, mainDir, "main")
		}
		if w.RepoRoot != mainDir || w.Worktree != wtDir || w.Branch != branch {
			t.Fatalf("worktree git place = (root=%q, wt=%q, branch=%q), want (%q, %q, %q)",
				w.RepoRoot, w.Worktree, w.Branch, mainDir, wtDir, branch)
		}
		if sub.RepoRoot != mainDir || sub.Worktree != mainDir || sub.Branch != "main" {
			t.Fatalf("subdir git place = (root=%q, wt=%q, branch=%q), want (%q, %q, %q)",
				sub.RepoRoot, sub.Worktree, sub.Branch, mainDir, mainDir, "main")
		}
		if m.SpaceID != projSpace+mainDir || m.SpaceName != "app" {
			t.Fatalf("main space = (%q, %q), want (%q, %q)", m.SpaceID, m.SpaceName, projSpace+mainDir, "app")
		}
		return scenarioResult{sessions: got, mainDir: mainDir, wtDir: wtDir, subDir: subDir}
	}

	t.Run("external worktree merges into main repository project space", func(t *testing.T) {
		res := runScenario(t, scenarioOpts{})
		m := res.sessions[mainSID]
		w := res.sessions[wtSID]
		if w.SpaceID != m.SpaceID || w.SpaceName != "app" {
			t.Fatalf("worktree space = (%q, %q), want same as main (%q, %q)", w.SpaceID, w.SpaceName, m.SpaceID, "app")
		}
	})

	t.Run("explicit herdr workspace owning worktree is preserved", func(t *testing.T) {
		res := runScenario(t, scenarioOpts{withHerdrWorktreeWS: true})
		w := res.sessions[wtSID]
		if w.SpaceID != "w5" || w.SpaceName != "wt-ws" || w.SpaceIndex != 5 {
			t.Fatalf("herdr-owned worktree space = (%q, %q, #%d), want (w5, wt-ws, #5)",
				w.SpaceID, w.SpaceName, w.SpaceIndex)
		}
	})

	t.Run("runtime row carrying repo_root and worktree merges when no workspace owns worktree", func(t *testing.T) {
		res := runScenario(t, scenarioOpts{presetGitPlace: true})
		m := res.sessions[mainSID]
		for _, sid := range []string{wtSID, wtEmptySpaceSID} {
			w := res.sessions[sid]
			if w.SpaceID != m.SpaceID || w.SpaceName != "app" {
				t.Fatalf("%s space = (%q, %q), want same as main (%q, %q)", sid, w.SpaceID, w.SpaceName, m.SpaceID, "app")
			}
		}
	})

	t.Run("runtime row carrying repo_root and worktree preserves explicit herdr workspace", func(t *testing.T) {
		res := runScenario(t, scenarioOpts{withHerdrWorktreeWS: true, presetGitPlace: true})
		for _, sid := range []string{wtSID, wtEmptySpaceSID} {
			w := res.sessions[sid]
			if w.SpaceID != "w5" || w.SpaceName != "wt-ws" || w.SpaceIndex != 5 {
				t.Fatalf("%s herdr-owned space = (%q, %q, #%d), want (w5, wt-ws, #5)",
					sid, w.SpaceID, w.SpaceName, w.SpaceIndex)
			}
		}
	})

	t.Run("main checkout subdirectory stays in its own project space", func(t *testing.T) {
		res := runScenario(t, scenarioOpts{})
		sub := res.sessions[subSID]
		wantID := projSpace + res.subDir
		if sub.SpaceID != wantID || sub.SpaceName != "ui" {
			t.Fatalf("main-checkout subdir space = (%q, %q), want (%q, %q)",
				sub.SpaceID, sub.SpaceName, wantID, "ui")
		}
	})
}
