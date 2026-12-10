package node

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func stubUserProcessArgv(t *testing.T, fn func(bool) (map[int][]string, bool, bool)) {
	t.Helper()
	old := listUserProcessArgv
	listUserProcessArgv = fn
	t.Cleanup(func() { listUserProcessArgv = old })
}

func stubProcOpenFiles(t *testing.T, fn func(int) []string) {
	t.Helper()
	old := procOpenFiles
	procOpenFiles = fn
	t.Cleanup(func() { procOpenFiles = old })
}

func stubProcessTable(t *testing.T, fn func(context.Context) (map[int]proc, error)) {
	t.Helper()
	old := listProcessTable
	listProcessTable = fn
	t.Cleanup(func() { listProcessTable = old })
}

// Covers live process recovery when pane.process_info does not directly name Claude:
// --resume <id> cmdline, --session-id <id> cmdline, open transcript fd, wrapper descendants,
// and rejection of -p one-shots or /clear-switched processes.
func TestLiveClaudeRecoveryBySessionIDAndOpenFD(t *testing.T) {
	t.Run("recovers live process via --resume cmdline and rejects -p print process", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = &hookTurns{}

		const (
			printPID = 5101
			livePID  = 5102
		)
		run := withProcesses(t)
		run(printPID, true)
		run(livePID, true)

		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case printPID:
				return []string{"claude", "-p", "--resume", sidA, "--permission-mode", proto.ModeBypass}, nil
			case livePID:
				return []string{"claude", "--resume", sidA, "--permission-mode", "default"}, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{
				printPID: {"claude", "-p", "--resume", sidA, "--permission-mode", proto.ModeBypass},
				livePID:  {"claude", "--resume", sidA, "--permission-mode", "default"},
			}, true, true
		})

		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			run(livePID, false)
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool { return strings.Contains(typed, "--permission-mode "+proto.ModeBypass) })

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("cmdline recovery failed: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart (must ignore -p bypass process)", str(ans["applied"]))
		}
		waitFor(t, "restarted via cmdline recovery", func() bool { return restartTyped(f) != "" && n.switches().restartMode(sidA) == "" })
		waitFor(t, "settled", func() bool { return !n.switches().inFlight(sidA) })
	})

	t.Run("recovers live process via open transcript fd and ignores cleared session", func(t *testing.T) {
		n, _, home, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = &hookTurns{}
		transcriptPath := writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Minute),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)

		const (
			clearedPID = 5201 // started with --resume sidA, then /clear moved sessions/5201.json to sidB
			openFDPID  = 5202 // bare claude holding sidA's transcript open
		)
		run := withProcesses(t)
		run(clearedPID, true)
		run(openFDPID, true)
		writeClaudeSession(t, home, clearedPID, sidB, "cli")

		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case clearedPID:
				return []string{"claude", "--resume", sidA}, nil
			case openFDPID:
				return []string{"claude"}, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) {
			return map[int][]string{
				clearedPID: {"claude", "--resume", sidA},
				openFDPID:  {"claude"},
			}, true, true
		})
		stubProcOpenFiles(t, func(pid int) []string {
			if pid == openFDPID {
				return []string{transcriptPath}
			}
			return nil
		})

		gotPID, _ := n.liveClaudeProcess(context.Background(), sidA)
		if gotPID != openFDPID {
			t.Fatalf("liveClaudeProcess = %d, want open-fd pid %d (not cleared pid %d)", gotPID, openFDPID, clearedPID)
		}
	})

	t.Run("recovers live process from descendant below pane wrapper", func(t *testing.T) {
		n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = &hookTurns{}

		const (
			wrapperPID = 5301
			claudePID  = 5302
		)
		run := withProcesses(t)
		run(wrapperPID, true)
		run(claudePID, true)

		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case wrapperPID:
				return []string{"bash", "-lc", "exec wrapper"}, nil
			case claudePID:
				return []string{"claude", "--session-id", sidA}, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })
		stubProcessTable(t, func(context.Context) (map[int]proc, error) {
			return map[int]proc{
				wrapperPID: {ppid: 1, cmd: "bash"},
				claudePID:  {ppid: wrapperPID, cmd: "claude"},
			}, nil
		})
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": wrapperPID, "name": "bash", "argv0": "bash"}},
			},
		})

		gotPID, _ := n.liveClaudeProcess(context.Background(), sidA)
		if gotPID != claudePID {
			t.Fatalf("liveClaudeProcess via descendant = %d, want %d", gotPID, claudePID)
		}
	})

	t.Run("fallback modes_process_unknown copy never tells user to wait for agent reply", func(t *testing.T) {
		if strings.Contains(strings.ToLower(errRestartProcessUnknown.Error()), "answered") ||
			strings.Contains(strings.ToLower(errRestartProcessUnknown.Error()), "wait for") {
			t.Fatalf("errRestartProcessUnknown still tells user to wait: %q", errRestartProcessUnknown.Error())
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			for _, key := range []string{"rpc-errors.modes_process_unknown", "apierr-apierr.modes_process_unknown_machine"} {
				msg := i18n.T(lang, key, i18n.Args{"machine": "dev-box"})
				for _, forbidden := range []string{"Wait for the", "等 Agent 回复", "応答を待"} {
					if strings.Contains(msg, forbidden) {
						t.Errorf("%s %s still contains %q: %q", lang, key, forbidden, msg)
					}
				}
			}
		}
	})
}

// Covers stopped-session persistence for permission_mode, model, and effort across offline sessions,
// external transcript-backed sessions, and stale "unknown" herdr panes, plus launch flags on Resume/send.
func TestStoppedClaudePersistsModeModelEffortAndAppliesOnNextStart(t *testing.T) {
	t.Run("persists mode, model, effort on offline session and launches with saved flags on Resume", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "proj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		n.state.put(sidA, sessionState{
			Launcher:        "claude",
			Cwd:             cwd,
			StartedAt:       time.Now().Add(-time.Hour),
			AppMode:         "default",
			AppModeExplicit: true,
		})

		// Model-only change on stopped session returns applied="resume".
		ansModel, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "claude-opus-4-6"})
		if err != nil {
			t.Fatalf("stopped model pick failed: %v", err)
		}
		if str(ansModel["applied"]) != "resume" || ansModel["changed"] != true {
			t.Fatalf("model answer = %+v, want applied=resume changed=true", ansModel)
		}

		// Effort-only change on stopped session returns applied="resume".
		ansEffort, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "effort": "high"})
		if err != nil {
			t.Fatalf("stopped effort pick failed: %v", err)
		}
		if str(ansEffort["applied"]) != "resume" || ansEffort["changed"] != true {
			t.Fatalf("effort answer = %+v, want applied=resume changed=true", ansEffort)
		}

		// Permission mode change on stopped session returns applied="resume".
		ansMode, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("stopped bypass pick failed: %v", err)
		}
		if str(ansMode["applied"]) != "resume" || ansMode["changed"] != true {
			t.Fatalf("mode answer = %+v, want applied=resume changed=true", ansMode)
		}

		// Simulate node restart: clear in-memory n.modes and offline scan cache.
		n.mu.Lock()
		n.modes = map[string]sessionModes{}
		n.mu.Unlock()
		forgetOfflineScan()

		r := n.fillResume(sidA, resumed{})
		if r.mode != proto.ModeBypass || r.effort != "high" || r.execution.Model != "claude-opus-4-6" {
			t.Fatalf("fillResume after restart = mode:%q effort:%q model:%q, want bypassPermissions/high/claude-opus-4-6",
				r.mode, r.effort, r.execution.Model)
		}

		// Resuming launches Claude with all saved flags.
		f.reply("workspace.list", map[string]any{"workspaces": []any{}})
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w1"},
			"tab":       map[string]any{"tab_id": "w1:t1"},
			"root_pane": map[string]any{"pane_id": "w1:p1"},
		})
		startHerdr(f, "w1:p1", proto.StatusIdle)
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
		if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": sidA}); err != nil {
			t.Fatalf("session.start resume failed: %v", err)
		}
		launched := restartTyped(f)
		for _, flag := range []string{"--resume " + sidA, "--permission-mode " + proto.ModeBypass, "--effort high", "--model claude-opus-4-6"} {
			if !strings.Contains(launched, flag) {
				t.Errorf("resume command %q missing %q", launched, flag)
			}
		}
	})

	t.Run("send-triggered start on stopped fresh fork launches with saved mode, model, effort", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "forkproj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		n.state.put(sidA, sessionState{
			Launcher:  "claude",
			Cwd:       cwd,
			FreshFork: true,
			StartedAt: time.Now().Add(-time.Hour),
		})
		ans, err := request(t, n, "session.modes", map[string]any{
			"session_id":      sidA,
			"permission_mode": proto.ModeBypass,
			"model":           "claude-opus-4-6",
			"effort":          "high",
		})
		if err != nil {
			t.Fatalf("stopped fresh fork modes failed: %v", err)
		}
		if str(ans["applied"]) != "resume" {
			t.Fatalf("applied = %q, want resume", str(ans["applied"]))
		}
		f.reply("workspace.list", map[string]any{"workspaces": []any{}})
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w1"},
			"tab":       map[string]any{"tab_id": "w1:t1"},
			"root_pane": map[string]any{"pane_id": "w1:p1"},
		})
		startHerdr(f, "w1:p1", proto.StatusIdle)
		f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
		if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "continue", "owner_input": true}); err != nil {
			t.Fatalf("session.send on stopped fresh fork failed: %v", err)
		}
		launched := restartTyped(f)
		for _, flag := range []string{"--resume " + sidA, "--permission-mode " + proto.ModeBypass, "--effort high", "--model claude-opus-4-6"} {
			if !strings.Contains(launched, flag) {
				t.Errorf("send-triggered start command %q missing %q", launched, flag)
			}
		}
	})

	t.Run("stale unknown herdr pane with no live claude saves settings instead of modes_process_unknown", func(t *testing.T) {
		n, f, home := herdrNode(t)
		cwd := filepath.Join(home, "proj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)
		n.state.put(sidA, sessionState{
			Launcher:  "claude",
			Cwd:       cwd,
			Pane:      "w1:p1",
			StartedAt: time.Now().Add(-time.Hour),
		})
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusUnknown, "w1:p1", "w1:t1", "w1", cwd, ""))
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
			},
		})
		f.setScreen("w1:p1", "user@host:~/proj$ \n")
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		ans, err := request(t, n, "session.modes", map[string]any{
			"session_id":      sidA,
			"permission_mode": proto.ModeBypass,
			"model":           "claude-sonnet-4-6",
			"effort":          "medium",
		})
		if err != nil {
			t.Fatalf("stale unknown pane mode switch failed: %v", err)
		}
		if str(ans["applied"]) != "resume" {
			t.Fatalf("applied = %q, want resume", str(ans["applied"]))
		}
		r := n.fillResume(sidA, resumed{})
		if r.mode != proto.ModeBypass || r.effort != "medium" || r.execution.Model != "claude-sonnet-4-6" {
			t.Fatalf("fillResume after stale pane save = mode:%q effort:%q model:%q", r.mode, r.effort, r.execution.Model)
		}
	})

	t.Run("external stopped Claude transcript saves without polluting StartedByPersona", func(t *testing.T) {
		n, _, home := herdrNode(t)
		cwd := filepath.Join(home, "extproj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","permissionMode":"default","message":{"role":"user","content":"hi"}}`)

		ans, err := request(t, n, "session.modes", map[string]any{
			"session_id":      sidA,
			"permission_mode": proto.ModeBypass,
			"effort":          "high",
		})
		if err != nil {
			t.Fatalf("external stopped transcript save failed: %v", err)
		}
		if str(ans["applied"]) != "resume" {
			t.Fatalf("applied = %q, want resume", str(ans["applied"]))
		}
		if n.state.ownsLaunch(sidA) {
			t.Fatalf("external stopped transcript was marked as Persona-owned")
		}
		if _, isPersona := n.state.personaStart(sidA); isPersona {
			t.Fatalf("external stopped transcript appeared as personaStart")
		}
		r := n.fillResume(sidA, resumed{})
		if r.mode != proto.ModeBypass || r.effort != "high" {
			t.Fatalf("fillResume = mode:%q effort:%q, want bypassPermissions/high", r.mode, r.effort)
		}
	})

	t.Run("unknown session without transcript or state still returns 409 modes_not_running", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		_, err := request(t, n, "session.modes", map[string]any{"session_id": sidB, "permission_mode": proto.ModeBypass})
		if err == nil {
			t.Fatal("expected error for unknown session")
		}
		status, code := httpStatusForRPC(err)
		if status != http.StatusConflict || code != proto.CodeModesNotRunning {
			t.Fatalf("status=%d code=%q err=%v, want 409 %s", status, code, err, proto.CodeModesNotRunning)
		}
	})
}
