package reclaim

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

const DefaultTerminalGrace = 30 * time.Minute

// TerminalGrace parses the configured grace period. An invalid value retains
// the default and returns an error so the caller can report the setting.
func TerminalGrace(v string) (time.Duration, error) {
	switch strings.ToLower(v) {
	case "":
		return DefaultTerminalGrace, nil
	case "0", "off", "false", "never", "no":
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return DefaultTerminalGrace, errors.New("invalid terminal grace period")
	}
	return d, nil
}

// readFinishedScreen hashes the visible screen of ref, falling back to bounded bottom slices when herdr's socket
// truncates a full-screen read over 8 KB (truncated).
func readFinishedScreen(ctx context.Context, h host.Host, ref host.PaneRef, truncated error) ([32]byte, bool) {
	text, err := h.Read(ctx, ref, host.ReadOpts{Source: "visible"})
	if err == nil {
		return sha256.Sum256([]byte(text)), true
	}
	if errors.Is(err, truncated) {
		for _, lines := range []int{40, 30, 24, 16, 12} {
			text, err = h.Read(ctx, ref, host.ReadOpts{Source: "visible", Lines: lines})
			if err == nil {
				return sha256.Sum256([]byte(fmt.Sprintf("lines=%d\x00%s", lines, text))), true
			}
			if !errors.Is(err, truncated) {
				break
			}
		}
	}
	return [32]byte{}, false
}

// finishedCloseTick is how often the node looks; a short grace period is looked at four times within it.
func finishedCloseTick(grace time.Duration) time.Duration {
	tick := time.Minute
	if q := grace / 4; q < tick {
		tick = max(q, 5*time.Second)
	}
	return tick
}

// SaveTerminalTail captures a bounded tail before closing. Its presence does
// not establish that the terminal was successfully reclaimed.
func SaveTerminalTail(ctx context.Context, h host.Host, ref host.PaneRef, id, root string, write func(string, io.Reader) error) error {
	tail, err := h.Read(ctx, ref, host.ReadOpts{Source: "recent", Lines: 24})
	if err != nil {
		return err
	}
	return writeTerminalTail(root, id, ref.String(), tail, write)
}

func writeTerminalTail(root, id, pane, tail string, write func(string, io.Reader) error) error {
	if root == "" {
		return errors.New("node data directory is unavailable")
	}
	key := sha256.Sum256([]byte(id + "\x00" + pane))
	dir := filepath.Join(root, "finished-terminal-tails")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return write(filepath.Join(dir, fmt.Sprintf("%x.txt", key)), strings.NewReader(tail))
}
