//go:build linux

package node

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Simulates the real cross-PID-namespace deployment where herdr runs inside a container PID namespace
// (e.g. pid:[4026532850]) while personad runs in the host PID namespace (pid:[4026531836]).
// Covers --session-id, --resume, direct bypass switch, queued restart, PID collision safety,
// sessions/<container-pid>.json lookup via NSpid, and sibling-namespace herdr fallback.
func TestBypassAcrossPIDNamespaces(t *testing.T) {
	const (
		hostNS      = "pid:[4026531836]"
		containerNS = "pid:[4026532850]"
	)

	withPIDNS := func(t *testing.T, pidNS map[int]string, nspids map[int][]int, running map[int]bool) {
		t.Helper()
		oldSelf, oldNS, oldNSpids, oldRunning := readSelfPIDNS, readProcPIDNS, readProcNSpids, runningPIDs
		resetNSPIDCache()
		readSelfPIDNS = func() string { return hostNS }
		readProcPIDNS = func(pid int) string { return pidNS[pid] }
		readProcNSpids = func(pid int) []int { return nspids[pid] }
		runningPIDs = func() map[int]bool { return running }
		t.Cleanup(func() {
			readSelfPIDNS, readProcPIDNS, readProcNSpids, runningPIDs = oldSelf, oldNS, oldNSpids, oldRunning
			resetNSPIDCache()
		})
	}

	t.Run("session-id launch translates container PID via NSpid and restarts into bypass", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusWorking, nil)
		n.hooks = &hookTurns{}

		const (
			containerPID = 1802499
			hostPID      = 3981990
		)
		run := withProcesses(t)
		run(hostPID, true)
		// Host PID 1802499 does NOT exist in the host namespace (or is an unrelated host process).
		run(containerPID, false)

		peerPID := os.Getpid() // fakeHerdr runs in this test process, so SO_PEERCRED reports os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, containerPID}},
			map[int]bool{hostPID: true},
		)

		claudeArgv := []string{"claude", "--session-id", sidA, "--permission-mode", "acceptEdits", "--model", "sonnet"}
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			if pid == hostPID {
				return claudeArgv, nil
			}
			return nil, errors.New("no such process")
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": claudeArgv},
				},
			},
		})

		// Picking bypass while the agent works queues the restart for the translated host PID.
		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("session.modes bypass failed across PID namespaces: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart", str(ans["applied"]))
		}
		if gotPID, _ := n.switches().restartProcess(sidA); gotPID != hostPID {
			t.Fatalf("queued restart pid = %d, want host pid %d", gotPID, hostPID)
		}

		// While the agent is working, the first try puts itself off until the turn ends.
		sh := n.switches()
		waitFor(t, "first try backed off while working", func() bool {
			sh.mu.Lock()
			defer sh.mu.Unlock()
			r := sh.restarts[sidA]
			return r != nil && !r.applying && !r.retryAt.IsZero()
		})

		// Once the turn ends and the pane becomes idle, the node quits via herdr and resumes in bypassPermissions.
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			run(hostPID, false)
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--resume "+sidA) && strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})
		f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
		sh.mu.Lock()
		if r := sh.restarts[sidA]; r != nil {
			r.retryAt = time.Time{}
		}
		sh.mu.Unlock()
		n.tryModeRestart(sidA)
		waitFor(t, "restarted in bypass", func() bool { return restartTyped(f) != "" && n.switches().restartMode(sidA) == "" })
		waitFor(t, "restart settled", func() bool { return !n.switches().inFlight(sidA) })
	})

	t.Run("resume launch with colliding unrelated host PID translates via container namespace", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = &hookTurns{}

		const (
			containerPID = 1802500
			hostPID      = 3982000
		)
		run := withProcesses(t)
		run(hostPID, true)
		// Colliding host PID belongs to a completely different session in the host PID namespace!
		run(containerPID, true)

		peerPID := os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostPID: containerNS, containerPID: hostNS},
			map[int][]int{hostPID: {hostPID, containerPID}, containerPID: {containerPID}},
			map[int]bool{hostPID: true, containerPID: true},
		)

		resumeArgv := []string{"claude", "--resume", sidA, "--permission-mode", "acceptEdits"}
		unrelatedArgv := []string{"claude", "--resume", sidB, "--dangerously-skip-permissions"}
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case hostPID:
				return resumeArgv, nil
			case containerPID:
				return unrelatedArgv, nil
			default:
				return nil, errors.New("no such process")
			}
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": resumeArgv},
				},
			},
		})
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			run(hostPID, false)
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})

		// Must NOT confuse colliding host PID 1802500 (which has --dangerously-skip-permissions) with our container process!
		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("session.modes bypass failed: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart (colliding host PID must not fool bypass detection)", str(ans["applied"]))
		}
		waitFor(t, "restarted", func() bool { return restartTyped(f) != "" && n.switches().restartMode(sidA) == "" })
		waitFor(t, "settled", func() bool { return !n.switches().inFlight(sidA) })
	})

	t.Run("session-id launch already carrying bypass flag switches directly via shift+tab", func(t *testing.T) {
		n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = &hookTurns{}

		const (
			containerPID = 1802510
			hostPID      = 3982010
		)
		run := withProcesses(t)
		run(hostPID, true)
		run(containerPID, false)

		peerPID := os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS, hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, containerPID}},
			map[int]bool{hostPID: true},
		)

		bypassArgv := []string{"claude", "--session-id", sidA, "--allow-dangerously-skip-permissions"}
		oldArgv := processArgv
		processArgv = func(pid int) ([]string, error) {
			if pid == hostPID {
				return bypassArgv, nil
			}
			return nil, errors.New("no such process")
		}
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": bypassArgv},
				},
			},
		})
		f.setScreen("w1:p1", "────────────\n❯ \n────────────\n? for shortcuts\n")
		f.after(func(c herdrCall) {
			if isKeys("shift+tab")(c) && str(c.Params["pane_id"]) == "w1:p1" {
				f.setScreen("w1:p1", "────────────\n❯ \n────────────\n⏵⏵ bypass permissions on (shift+tab to cycle)\n")
			}
		})

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("session.modes bypass direct switch failed: %v", err)
		}
		if str(ans["applied"]) != "now" {
			t.Fatalf("applied = %q, want now", str(ans["applied"]))
		}
		if restartTyped(f) != "" {
			t.Fatalf("unexpected restart when process already had bypass flag")
		}
	})

	t.Run("sibling PID namespace invisible to host /proc still restarts through herdr", func(t *testing.T) {
		useSignedInClaudeProbe(t)
		n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
		n.hooks = &hookTurns{}

		const containerPID = 1802599
		run := withProcesses(t)
		run(containerPID, false)

		peerPID := os.Getpid()
		withPIDNS(t,
			map[int]string{peerPID: containerNS},
			map[int][]int{},
			map[int]bool{},
		)
		oldArgv := processArgv
		processArgv = func(int) ([]string, error) { return nil, errors.New("no such process") }
		t.Cleanup(func() { processArgv = oldArgv })
		stubUserProcessArgv(t, func(bool) (map[int][]string, bool, bool) { return nil, true, true })

		claudeArgv := []string{"claude", "--session-id", sidA, "--permission-mode", "acceptEdits"}
		f.reply("pane.process_info", map[string]any{
			"process_info": map[string]any{
				"foreground_processes": []any{
					map[string]any{"pid": containerPID, "name": "2.1.312", "argv": claudeArgv},
				},
			},
		})
		quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), func() {
			f.reply("pane.process_info", map[string]any{
				"process_info": map[string]any{
					"foreground_processes": []any{map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}},
				},
			})
		})
		comesUpWhen(f, "w1:p1", func(typed string) bool {
			return strings.Contains(typed, "--permission-mode "+proto.ModeBypass)
		})

		ans, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "permission_mode": proto.ModeBypass})
		if err != nil {
			t.Fatalf("sibling namespace bypass failed: %v", err)
		}
		if str(ans["applied"]) != "restart" {
			t.Fatalf("applied = %q, want restart", str(ans["applied"]))
		}
		waitFor(t, "restarted via herdr pane identity", func() bool { return restartTyped(f) != "" && n.switches().restartMode(sidA) == "" })
		waitFor(t, "settled", func() bool { return !n.switches().inFlight(sidA) })
	})

	t.Run("claudeSessionFile resolves container sessions/<inner-pid>.json via NSpid and parseStatusNSpid parses /proc/status", func(t *testing.T) {
		got := parseStatusNSpid([]byte("Name:\tclaude\nPid:\t3981990\nNSpid:\t3981990\t1802499\nUid:\t1000\n"))
		if len(got) != 2 || got[0] != 3981990 || got[1] != 1802499 {
			t.Fatalf("parseStatusNSpid = %v, want [3981990 1802499]", got)
		}

		n, _, home := herdrNode(t)
		const (
			containerPID = 1802611
			hostPID      = 3982111
		)
		writeClaudeSession(t, home, containerPID, sidA, "cli")
		withPIDNS(t,
			map[int]string{hostPID: containerNS},
			map[int][]int{hostPID: {hostPID, containerPID}},
			map[int]bool{hostPID: true},
		)
		sf := n.claudeSessionFile(hostPID)
		if readClaudeSessionID(sf) != sidA {
			t.Fatalf("claudeSessionFile(%d) = %q (sid=%q), want session %s from container pid file", hostPID, sf, readClaudeSessionID(sf), sidA)
		}
		// Hook peer PID translation maps container AgentPID to host PID.
		translated, _ := translatePeerPID(hostPID, containerPID, "linux:123")
		if translated != hostPID {
			t.Fatalf("translatePeerPID = %d, want %d", translated, hostPID)
		}
	})
}
