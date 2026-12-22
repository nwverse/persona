package node

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Cursor CLI subscription usage via local `cursor-agent` output (docs/server/usage-windows.md).
//
// Persona never reads ~/.cursor OAuth tokens or makes direct requests to api2.cursor.sh. Instead,
// in a bounded background poll mirroring usagewindows_claude.go, the node invokes the locally
// installed `cursor-agent` CLI without starting any model conversation:
//
//   1. `cursor-agent about --format json` (falling back to plain `cursor-agent about`) for the
//      subscription tier and signed-in email (hashed locally into an opaque SHA-256 account_key).
//   2. A short-lived headless PTY running `cursor-agent --trust` in an empty temp directory that
//      triggers `/usage`, reads the rendered allowance panel (Included, optional Auto / API, and
//      reset date), exits cleanly, and kills its entire process group on completion or timeout.
//
// Polling is debounced by usagequota.ShouldProbeCursor: at most every 5 minutes when Cursor was
// active or a window reset elapsed, 30-minute backoff when a probe fails or returns no windows,
// and no idle wakeup when there is no recent local Cursor activity.

const (
	cursorUsageAboutTimeout = 15 * time.Second
	cursorUsagePTYTimeout   = 20 * time.Second
	cursorUsageExitGrace    = 500 * time.Millisecond
)

type cursorUsageProbe struct {
	at         time.Time
	hasWindows bool
	nextReset  time.Time
}

var (
	// cursorUsageFindBin locates the local cursor-agent binary; swapped in tests.
	cursorUsageFindBin = defaultFindCursorUsageBin

	// cursorUsageAboutRun executes `cursor-agent about` and returns raw output; swapped in tests.
	cursorUsageAboutRun = defaultRunCursorAbout

	// cursorUsagePTYRun executes the headless PTY `/usage` probe and returns raw output; swapped in tests.
	cursorUsagePTYRun = defaultRunCursorUsagePTY

	// cursorUsageNow provides the current time; swapped in tests.
	cursorUsageNow = time.Now
)

func defaultFindCursorUsageBin() string {
	for _, envKey := range []string{"PERSONA_CURSOR_BIN", "CURSOR_AGENT_BIN"} {
		if p := strings.TrimSpace(os.Getenv(envKey)); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
				return p
			}
			if looked, err := exec.LookPath(p); err == nil {
				return looked
			}
		}
	}
	bin := "cursor-agent"
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, dir := range []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
	} {
		cand := filepath.Join(dir, bin)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
			return cand
		}
	}
	return ""
}

func cursorUsageEnv() []string {
	return withoutEnv(desktopSeedEnv(os.Environ()), []string{
		"HERDR_PANE_ID",
		"HC_TERMINAL_ID",
		"TMUX_PANE",
	})
}

func defaultRunCursorAbout(ctx context.Context, bin string) ([]byte, error) {
	run := func(args ...string) ([]byte, error) {
		aboutCtx, cancel := context.WithTimeout(ctx, cursorUsageAboutTimeout)
		defer cancel()
		cmd := exec.CommandContext(aboutCtx, bin, args...)
		cmd.Env = cursorUsageEnv()
		killGroupOnCancel(cmd)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return out.Bytes(), err
	}
	if out, err := run("about", "--format", "json"); err == nil && len(bytes.TrimSpace(out)) > 0 {
		return out, nil
	}
	return run("about")
}

// cursorActiveSince reports whether Cursor has an active runtime session or modified its local
// session/chat stores under ~/.cursor after since.
func (n *Node) cursorActiveSince(since time.Time) bool {
	if n.runtimes != nil {
		for _, s := range n.runtimes.appendSessions(nil) {
			if strings.EqualFold(s.Agent, "cursor") && (s.Status == proto.StatusWorking || s.UpdatedAt.After(since)) {
				return true
			}
		}
	}
	if n.home == "" {
		return false
	}
	root := filepath.Join(n.home, ".cursor")
	if _, ok := n.dirReadable(root, time.Now().Add(n.dirProbes.ListBudget())); !ok {
		return false
	}
	for _, sub := range []string{"chats", "projects", "acp-sessions"} {
		p := filepath.Join(root, sub)
		if st, err := os.Stat(p); err == nil && st.ModTime().After(since) {
			return true
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.ModTime().After(since) {
				return true
			}
		}
	}
	return false
}

// cursorConfigPresent reports whether the node's home has a readable ~/.cursor directory.
// Like usageWindowClaudeDirs, this avoids spawning cursor-agent on machines (or isolated tests)
// that have never used Cursor.
func (n *Node) cursorConfigPresent() bool {
	if n.home == "" {
		return false
	}
	root := filepath.Join(n.home, ".cursor")
	if _, ok := n.dirReadable(root, time.Now().Add(n.dirProbes.ListBudget())); !ok {
		return false
	}
	st, err := os.Stat(root)
	return err == nil && st.IsDir()
}

// collectCursorCLIUsage probes the local `cursor-agent` CLI outside the usageWin lock when due,
// writing any collected account into found and returning the updated probe state.
func (n *Node) collectCursorCLIUsage(
	ctx context.Context,
	prev cursorUsageProbe,
	seen bool,
	found map[string]proto.UsageNodeAccount,
	manual bool,
) (cursorUsageProbe, bool) {
	if ctx.Err() != nil || !n.cursorConfigPresent() {
		return prev, false
	}
	bin := cursorUsageFindBin()
	if bin == "" {
		return prev, false
	}
	now := cursorUsageNow().UTC()
	active := seen && n.cursorActiveSince(prev.at)
	if !usagequota.ShouldProbeCursor(now, prev.at, prev.hasWindows, prev.nextReset, seen, active, manual) {
		return prev, false
	}

	var about usagequota.CursorAbout
	if aboutRaw, err := cursorUsageAboutRun(ctx, bin); err == nil {
		if parsed, ok := usagequota.ParseCursorAbout(aboutRaw); ok {
			about = parsed
		}
	}
	if ctx.Err() != nil {
		return prev, false
	}

	panelRaw, err := cursorUsagePTYRun(ctx, bin)
	if ctx.Err() != nil {
		return prev, false
	}

	// Record finishedAt after the CLI exits so any file timestamps touched by the probe itself
	// never look like new user activity on the next polling round.
	finishedAt := cursorUsageNow().UTC()
	nextProbe := cursorUsageProbe{at: finishedAt}
	if err != nil {
		return nextProbe, true
	}

	acct, ok := usagequota.ParseCursorUsagePanel(panelRaw, about, finishedAt)
	if !ok || len(acct.Windows) == 0 {
		return nextProbe, true
	}
	acctKey := usagequota.CursorAccountKey(about.Email)
	sourceSuffix := "default"
	if acctKey != "" {
		sourceSuffix = acctKey[:16]
	}
	source := usagequota.CursorUsagePrefix + sourceSuffix
	found[source] = proto.UsageNodeAccount{
		UsageAccount: acct,
		AccountKey:   acctKey,
		SourceKey:    source,
	}
	nextProbe.hasWindows = true
	nextProbe.nextReset = earliestWindowReset(acct.Windows)
	return nextProbe, true
}
