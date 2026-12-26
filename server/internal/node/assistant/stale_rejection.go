package assistant

import (
	"crypto/sha256"
	"sync"
	"time"
)

// StaleRejection identifies the first failed guard. Runtime and transcript
// values never become log fields.
type StaleRejection uint8

const (
	StaleAllowed StaleRejection = iota
	StaleRecovering
	staleTasks
	staleNotWorking
	staleNotDue
	staleRecordUnknown
	staleRecordActive
	staleRecordRecent
	staleTranscriptMissing
	staleTranscriptUnknown
	staleTranscriptOpen
	StaleStateChanged
)

var rejectionNames = [...]string{
	StaleRecovering:        "recovering",
	staleTasks:             "background_tasks",
	staleNotWorking:        "not_turn_work",
	staleNotDue:            "not_due",
	staleRecordUnknown:     "record_unknown",
	staleRecordActive:      "record_active",
	staleRecordRecent:      "record_recent",
	staleTranscriptMissing: "transcript_missing",
	staleTranscriptUnknown: "transcript_unknown",
	staleTranscriptOpen:    "transcript_open",
	StaleStateChanged:      "state_changed",
}

func StaleProbeRejection(working bool, tasks int, quiet time.Duration, now, last time.Time, timing StaleTurnTiming) StaleRejection {
	switch {
	case StaleCheckDue(working, quiet, now, last, timing):
		return StaleAllowed
	case tasks != 0:
		return staleTasks
	case !working:
		return staleNotWorking
	default:
		return staleNotDue
	}
}

// Resolve the path only after the original idle check passes.
func ClaudeEvidenceRejection(status string, since, now time.Time, ok bool, timing StaleTurnTiming, id string, pathFor func(string) string) StaleRejection {
	if !ClaudeRuntimeRecordIdle(status, since, now, ok, timing) {
		switch {
		case !ok || since.IsZero():
			return staleRecordUnknown
		case status != "idle" && status != "shell":
			return staleRecordActive
		default:
			return staleRecordRecent
		}
	}
	path := pathFor(id)
	if path == "" {
		return staleTranscriptMissing
	}
	over, known := TranscriptTurnOver(path)
	if !known {
		return staleTranscriptUnknown
	}
	if !over {
		return staleTranscriptOpen
	}
	return StaleAllowed
}

type rejectionKey struct {
	session [sha256.Size]byte
	reason  StaleRejection
}

type rejectionLog struct {
	mu    sync.Mutex
	until map[rejectionKey]time.Time
	sweep time.Time
}

// Keep the window across process replacements and node reconnects.
var staleRejections rejectionLog

func LogStaleRejection(id string, reason StaleRejection, quiet time.Duration, logf func(string, ...any)) {
	staleRejections.log(id, reason, quiet, logf)
}

func (l *rejectionLog) log(id string, reason StaleRejection, quiet time.Duration, logf func(string, ...any)) {
	if reason == StaleAllowed || int(reason) >= len(rejectionNames) {
		return
	}
	key := rejectionKey{sha256.Sum256([]byte(id)), reason}
	if l.allow(key) {
		logf("assistant %x: stale turn rejected reason=%s quiet=%s", key.session[:6], rejectionNames[reason], quiet.Round(time.Second))
	}
}

func (l *rejectionLog) allow(key rejectionKey) bool {
	const window = 5 * time.Minute
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Before(l.until[key]) {
		return false
	}
	if l.until == nil {
		l.until = make(map[rejectionKey]time.Time)
	}
	if !now.Before(l.sweep) {
		for k, expiry := range l.until {
			if !now.Before(expiry) {
				delete(l.until, k)
			}
		}
		l.sweep = now.Add(window)
	}
	l.until[key] = now.Add(window)
	return true
}
