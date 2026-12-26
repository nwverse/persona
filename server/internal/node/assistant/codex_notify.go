package assistant

import (
	"bufio"
	"io"
)

const (
	// DefaultCodexLineMax is the maximum JSON-RPC line length accepted from the
	// Codex app-server before the reader stops the process.
	DefaultCodexLineMax = 64 * 1024 * 1024
	// CodexScannerInitBuf is the initial buffer allocated for scanning
	// app-server JSON-RPC frames.
	CodexScannerInitBuf = 64 * 1024
)

// ScanCodexJSONLines reads newline-delimited frames from r up to maxLine bytes,
// skipping empty lines and non-JSON shell banner lines, and passes each raw
// JSON object line to onLine. When maxLine is non-positive, DefaultCodexLineMax
// is used.
func ScanCodexJSONLines(r io.Reader, maxLine int, onLine func(line []byte)) error {
	if maxLine <= 0 {
		maxLine = DefaultCodexLineMax
	}
	initBuf := CodexScannerInitBuf
	if maxLine < initBuf {
		initBuf = maxLine
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, initBuf), maxLine)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' { // an interactive shell may print banners
			continue
		}
		if onLine != nil {
			onLine(line)
		}
	}
	return sc.Err()
}

// CodexMethodNotesActivity reports whether an incoming app-server frame counts
// as live turn activity. Replies (empty method) and deprecationNotice
// notifications from a watchdog thread/read leave the turn quiet.
func CodexMethodNotesActivity(method string, hasID bool) bool {
	return method != "" && (method != "deprecationNotice" || hasID)
}

// CodexNotificationActivityTurn returns the turn ID used to record activity
// for a Codex notification. turn/completed carries the turn ID inside the
// nested turn object rather than the top-level turnId field.
func CodexNotificationActivityTurn(method string, ev W123CodexNotification) string {
	if method == "turn/completed" {
		return ev.TurnObjectID()
	}
	return ev.TurnID()
}

// CodexThreadMatches reports whether a notification for eventThread belongs to
// a connection bound to connThread. Empty thread IDs are treated as matching.
func CodexThreadMatches(eventThread, connThread string) bool {
	return eventThread == "" || connThread == "" || eventThread == connThread
}

// CodexTurnStartedRevivesEnded reports whether a turn/started notification
// names the turn that has already completed and therefore must not revive it.
func CodexTurnStartedRevivesEnded(turnObjID, endedTurnID string) bool {
	return turnObjID != "" && endedTurnID == turnObjID
}
