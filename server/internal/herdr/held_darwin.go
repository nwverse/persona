package herdr

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// heldWait bounds lsof, which answers in about a tenth of a second.
const heldWait = 2 * time.Second

// HeldSockets are the paths of the unix sockets that herdr's processes hold, as the system tells, not herdr. It names
// a server herdr calls "not running" although it runs: one whose socket file is gone, or one that hangs and whose
// queue of connections is full. A server that ended holds none, even when its file is left.
func HeldSockets(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, heldWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nPw", "-U", "-a", "-c", "herdr", "-Fn")
	cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8") // without one, as under launchd, it writes é as \xc3\xa9
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// lsof ends with 1, saying nothing, when no such process holds a socket.
	if err != nil && (ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || len(out)+stderr.Len() > 0) {
		return nil, fmt.Errorf("lsof: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var held []string
	for line := range strings.Lines(string(out)) {
		if path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "n"); ok && strings.HasPrefix(path, "/") {
			held = append(held, path)
		}
	}
	return held, nil
}
