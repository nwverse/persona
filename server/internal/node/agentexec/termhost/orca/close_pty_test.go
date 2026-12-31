//go:build darwin || linux

package orca

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
)

func psHostProcs(ctx context.Context) (map[int]hostproc.Proc, error) {
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,tty=,comm=").Output()
	if err != nil {
		return nil, err
	}
	procs := make(map[int]hostproc.Proc)
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		tty := f[2]
		if tty == "?" || tty == "??" {
			tty = ""
		}
		procs[pid] = hostproc.NewProc(ppid, tty, filepath.Base(f[3]))
	}
	return procs, nil
}

func TestOrcaCloseInspectsRealMarkedShell(t *testing.T) {
	const pane = "fixture-tab:fixture-leaf"
	const original = "orca:" + pane
	cmd := exec.Command("/bin/sh", "-i")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/bin:/usr/bin", "HOME=" + cmd.Dir,
		"PERSONA_AGENT=1", nodeclient.OrcaPaneEnv + "=" + pane}
	terminal, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = terminal.Close()
		_ = cmd.Wait()
	})
	cwd, err := filepath.EvalSymlinks(cmd.Dir)
	if err != nil {
		t.Fatal(err)
	}
	inspector := NewCloseInspector(hostproc.Lister(psHostProcs), procinfo.StartMark)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		pid := cmd.Process.Pid
		owner := NewTerminalOwner(original, "", "", "", pid, procinfo.StartMark(pid), "", "")
		got, ok := inspector.Inspect(t.Context(), owner, 0)
		if ok && got.PID() == pid && got.Start() != "" && got.Cwd() == cwd {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for the marked shell in the foreground (last=%+v ok=%v)", got, ok)
		case <-ticker.C:
		}
	}
}
