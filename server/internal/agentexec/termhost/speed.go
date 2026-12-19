// Pure decision/record helpers for the Claude terminal /fast speed toggle.
// These are the execution-domain halves of the node's terminal_speed.go: the
// model/version gate, the bounded transcript confirmation read and the screen
// diff that recognises a refused /fast command. They take only primitives and
// leaf packages so the node keeps the live state and IO.

package termhost

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// SpeedRecordMost is the trailing transcript suffix scanned for a speed
// confirmation (matches the node's modelRecordMost).
const SpeedRecordMost = 4 << 20

// FastModel reports whether model on the given version can offer /fast in the
// observed environment. fastUnavailable/vertex mirror the node's procEnv.
func FastModel(model, version string, fastUnavailable, vertex bool) bool {
	model, _, _ = strings.Cut(model, "[")
	if i := strings.LastIndexAny(model, "-@"); i >= 0 && len(model[i+1:]) == 8 &&
		strings.IndexFunc(model[i+1:], func(r rune) bool { return r < '0' || r > '9' }) == -1 {
		model = model[:i]
	}
	if fastUnavailable {
		return false
	}
	switch model {
	case "claude-fable-5-2":
		return VersionAtLeast(version, [3]int{2, 1, 321})
	case "claude-opus-5-5", "claude-opus-5", "claude-opus-4-8":
		// On Vertex, /fast can switch an Opus session to Fable.
		return !vertex && VersionAtLeast(version, [3]int{2, 1, 205})
	default:
		return false
	}
}

// VersionAtLeast says whether version v ("2.1.318", "2.1.0-beta") is min or
// later; false when it is not one.
func VersionAtLeast(v string, min [3]int) bool {
	parts := strings.SplitN(strings.SplitN(v, "-", 2)[0], ".", 3)
	if len(parts) != 3 {
		return false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		if n != min[i] {
			return n > min[i]
		}
	}
	return true
}

// SpeedRecorded reports whether the trailing transcript suffix records an
// applied speed change for tier at or after started.
func SpeedRecorded(path string, size int64, tier string, started time.Time) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	start := max(size-SpeedRecordMost, 0)
	r := bufio.NewReader(io.NewSectionReader(f, start, size-start))
	if start > 0 {
		_, _ = r.ReadBytes('\n') // partial first record
	}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return false
		}
		s := transcript.SessionSpeed(line)
		if s.Applied && s.Tier == tier && !s.At.Before(started.Truncate(time.Millisecond)) {
			return true
		}
	}
}

// TerminalSpeedRefusal diffs the pre-command screen against the post-command
// screen and returns the first "Fast mode ..." refusal line, "" when none.
func TerminalSpeedRefusal(before, shown string) string {
	lines := func(s string) []string {
		return strings.Split(screen.Plain(s), "\n")
	}
	old := make(map[string]int)
	clean := func(s string) string {
		return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "■•⎿"))
	}
	for _, line := range lines(before) {
		old[clean(line)]++
	}
	for _, line := range lines(shown) {
		line = clean(line)
		if old[line] > 0 {
			old[line]--
			continue
		}
		if strings.HasPrefix(line, "Fast mode ") {
			if strings.HasPrefix(line, "Fast mode is not available") || strings.HasPrefix(line, "Fast mode has been disabled") ||
				strings.HasPrefix(line, "Fast mode requires") || strings.HasPrefix(line, "Fast mode unavailable") ||
				strings.HasPrefix(line, "Fast mode needs") {
				return line
			}
		}
	}
	return ""
}
