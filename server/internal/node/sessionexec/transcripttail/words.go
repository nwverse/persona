// Package transcripttail recovers an agent's last words when they fall outside a transcript's quick tail.
package transcripttail

import (
	"bytes"
	"os"

	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// Window is how much of a transcript's end the quick reader parses. One line can fill it.
	Window = 384 * 1024
	// Reach is how far before the tail LastWordsBefore looks for an agent's last words.
	Reach = 8 << 20
)

// LastWordsBefore returns the last assistant text in the transcript before end, read in expanding suffixes up to
// Reach, and whether their latest turn's close confirms success; "" when there is no text in that reach.
func LastWordsBefore(f *os.File, end int64) (string, bool) {
	if f == nil || end <= 0 {
		return "", false
	}
	var tm transcript.Meta
	for chunk := int64(Window); end > 0; chunk = min(chunk*2, Reach) {
		start := max(end-chunk, 0)
		buf := make([]byte, end-start)
		if n, err := f.ReadAt(buf, start); err != nil && n < len(buf) {
			return "", false
		}
		lines := bytes.Split(buf, []byte("\n"))
		if start > 0 && len(lines) > 0 {
			lines = lines[1:] // a partial line: whole in the next, larger window
		} else if start == 0 && len(lines) > 0 {
			lines[0] = bytes.TrimPrefix(lines[0], utf8BOM)
		}
		tm = transcript.Meta{}
		for _, line := range lines {
			if len(line) == 0 {
				continue
			}
			if isSkippedLargeUserLineForWords(line) {
				tm.ObserveSkippedUserSDK(line)
				if !bytes.Contains(line, toolResultKey) && !tm.Codex {
					tm.TurnOpen, tm.TurnClosed = true, false
					tm.ClaudeTurnStarted(bytes.Contains(line, taskNotificationKey))
				}
				continue
			}
			transcript.ParseLine(0, line, &tm)
		}
		if tm.LastText != "" {
			return tm.LastText, tm.TurnSucceeded()
		}
		if start == 0 || chunk == Reach {
			break
		}
		// Read the newer lines again in the larger window: a prompt after a close, or a close after its reply, changes
		// whether those words are the current turn's outcome rather than an older error preview.
	}
	return "", tm.TurnSucceeded()
}

// isSkippedLargeUserLineForWords matches Line's >8 KiB user skip condition without
// OrcaPrompt (LastWordsBefore only inspects assistant text and turn close state).
func isSkippedLargeUserLineForWords(line []byte) bool {
	return bytes.Contains(line, userTypeCompact) && len(line) > 8<<10 &&
		!notAPrompt(line) && !turnClosingUserLine(line) && !transcript.IsPureRequestMetaLine(line)
}

// notAPrompt: a user line that is not a message to the agent whatever its size: a compaction's summary or a meta line.
func notAPrompt(line []byte) bool {
	return bytes.Contains(line, []byte(`"isCompactSummary":true`)) || bytes.Contains(line, []byte(`"isMeta":true`))
}

var (
	requestInterruptedKey       = []byte(`[Request interrupted by user`)
	localCommandStdoutEscLower  = []byte(`\u003clocal-command-stdout`)
	localCommandStdoutEscUpper  = []byte(`\u003Clocal-command-stdout`)
	localCommandStderrEscLower  = []byte(`\u003clocal-command-stderr`)
	localCommandStderrEscUpper  = []byte(`\u003Clocal-command-stderr`)
	bashStdoutEscLower          = []byte(`\u003cbash-stdout`)
	bashStdoutEscUpper          = []byte(`\u003Cbash-stdout`)
	bashStderrEscLower          = []byte(`\u003cbash-stderr`)
	bashStderrEscUpper          = []byte(`\u003Cbash-stderr`)
	localCommandStdoutTagPrefix = []byte(`<local-command-stdout>`)
	localCommandStderrTagPrefix = []byte(`<local-command-stderr>`)
	bashStdoutTagPrefix         = []byte(`<bash-stdout>`)
	bashStderrTagPrefix         = []byte(`<bash-stderr>`)
	unicodeLTMarkerLower        = []byte(`\u003c`)
	unicodeLTMarkerUpper        = []byte(`\u003C`)
)

// hasLocalOutputMarker reports whether line contains any literal or JSON \u003c-escaped
// local-command or bash stdout/stderr marker.
func hasLocalOutputMarker(line []byte) bool {
	if bytes.IndexByte(line, '<') >= 0 {
		if bytes.Contains(line, localCommandStdoutTagPrefix) ||
			bytes.Contains(line, localCommandStderrTagPrefix) ||
			bytes.Contains(line, bashStdoutTagPrefix) ||
			bytes.Contains(line, bashStderrTagPrefix) {
			return true
		}
	}
	if bytes.Contains(line, unicodeLTMarkerLower) {
		if bytes.Contains(line, localCommandStdoutEscLower) ||
			bytes.Contains(line, localCommandStderrEscLower) ||
			bytes.Contains(line, bashStdoutEscLower) ||
			bytes.Contains(line, bashStderrEscLower) {
			return true
		}
	}
	if bytes.Contains(line, unicodeLTMarkerUpper) {
		if bytes.Contains(line, localCommandStdoutEscUpper) ||
			bytes.Contains(line, localCommandStderrEscUpper) ||
			bytes.Contains(line, bashStdoutEscUpper) ||
			bytes.Contains(line, bashStderrEscUpper) {
			return true
		}
	}
	return false
}

// hasLocalCommandOutputMarker reports whether line contains any literal or JSON \u003c-escaped
// local-command stdout/stderr marker (used for system subtype:"local_command" lines).
func hasLocalCommandOutputMarker(line []byte) bool {
	if bytes.IndexByte(line, '<') >= 0 {
		if bytes.Contains(line, localCommandStdoutTagPrefix) ||
			bytes.Contains(line, localCommandStderrTagPrefix) {
			return true
		}
	}
	if bytes.Contains(line, unicodeLTMarkerLower) {
		if bytes.Contains(line, localCommandStdoutEscLower) ||
			bytes.Contains(line, localCommandStderrEscLower) {
			return true
		}
	}
	if bytes.Contains(line, unicodeLTMarkerUpper) {
		if bytes.Contains(line, localCommandStdoutEscUpper) ||
			bytes.Contains(line, localCommandStderrEscUpper) {
			return true
		}
	}
	return false
}

// turnClosingUserLine reports whether a >8 KiB user line may close a Claude turn
// in full transcript.ParseLine (via [Request interrupted by user...] -> endTurn or
// <local-command-stdout/stderr> / <bash-stdout/stderr> -> endLocalTurn) and therefore
// must not take the >8 KiB skip branch that blindly sets TurnOpen=true, TurnClosed=false.
// Pure tool_result user lines stay on the fast path in O(1) structural checks without
// scanning their large tool-output payload, even if tool output quotes these markers,
// while mixed content[] lines (e.g. tool_result + interrupt or local-command/bash
// output text block) still fall through to full ParseLine.
func turnClosingUserLine(line []byte) bool {
	// Most >8 KiB user lines are pure tool_result arrays; structural check via
	// isPureToolResultUserLine skips string bodies via bytes.IndexByte without
	// scanning large payloads for every turn-closing marker.
	if bytes.Contains(line, toolResultKey) && isPureToolResultUserLine(line) {
		return false
	}
	return bytes.Contains(line, requestInterruptedKey) || hasLocalOutputMarker(line)
}
