package ultracode

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// Evidence is what a session's transcript says of the claude that writes it, and the session's model.
type Evidence struct {
	path      string    // the transcript's, "" for none
	value     *bool     // the switch as last written, nil: nothing said of it
	at        time.Time // when that was
	version   string    // the CLI's
	versionAt time.Time // when the line that said version was written
	model     string    // the model the session shows
	reading   bool      // the first read of a big transcript has not finished
}

// NewEvidence is what a look at the transcript at path found.
func NewEvidence(path string, value *bool, at time.Time, version string, versionAt time.Time, model string, reading bool) Evidence {
	return Evidence{path: path, value: value, at: at, version: version, versionAt: versionAt, model: model, reading: reading}
}

// state is one session's; the Book's lock guards it.
type state struct {
	persistMu sync.Mutex // serializes writes of this process observation; taken before the Book's lock
	recordwire.Ultracode
	pending       *bool
	note          string
	rejectedModel string
	applying      bool
	retryAt       time.Time
	// failures: attempts in a row that came to no verdict (a draft, a dialog, a screen that could not be read): each
	// waits longer before the next (backoff).
	failures       int
	awaitingHook   bool
	awaitingResume bool
	hookWait       time.Duration // how long after Since the awaited hook may come
	// hydrated: the stored observation is read in (locked), which waits for the session state to load.
	hydrated bool
	// dirty: observed before the state was loaded, written once it is (StateLoaded).
	dirty bool
}

// Retries of a queued switch that could not be typed: 3 s, doubling up to 5 minutes.
const (
	retryAfter = 3 * time.Second
	retryMax   = 5 * time.Minute
)

// backoff puts the next try of the queued switch off, longer after each in a row that came to nothing.
func (u *state) backoff(now time.Time) {
	d := retryAfter << min(u.failures, 7)
	u.retryAt = now.Add(min(d, retryMax))
	u.failures++
}

func (u *state) observe(seen Evidence) {
	if seen.value != nil && !seen.at.Before(u.Since) && seen.at.After(u.At) {
		u.Value, u.At = (*recordwire.UltracodeSwitch)(seen.value), seen.at
		u.note, u.rejectedModel = "", ""
		if *u.Value {
			u.LostAt = nil
			u.LostDismissed = true
		}
	}
	if u.rejectedModel != "" && seen.model != "" && seen.model != u.rejectedModel {
		u.note, u.rejectedModel = "", ""
	}
}

// versionNote is the upgrade note for the version the transcript last recorded, if this process recorded it. A line
// from before the process boundary says nothing of the CLI running now: a newer one resuming an old session has not
// written yet. Unknown: try the command, its verdict decides. Caller holds the Book's lock.
func (u *state) versionNote(seen Evidence) string {
	if seen.versionAt.Before(u.Since) || seen.versionAt.IsZero() && !u.Since.IsZero() {
		return ""
	}
	return versionNote(seen.version)
}

// locked is a session's ultracode state, with its stored process observation read in once the session state is loaded:
// read before, a session not loaded yet would have none, and an empty boundary would let an old process's evidence
// count for good. Caller holds the Book's lock.
func (s Switches) locked(id string) *state {
	if s.book.sessions == nil {
		s.book.sessions = map[string]*state{}
	}
	u := s.book.sessions[id]
	if u == nil {
		u = &state{}
		s.book.sessions[id] = u
	}
	if !u.hydrated && (s.records == nil || !s.records.IsLoading()) {
		u.hydrated = true
		var rec recordwire.Ultracode
		stored := false
		if s.records != nil {
			rec, stored = s.records.Ultracode(id)
		}
		// What this node saw before the state loaded stands when it has a process boundary of its own (a start or a
		// SessionStart since), and is written now; evidence without one gives way to the stored observation, which
		// knows the process it belongs to.
		if stored && (u.Since.IsZero() || rec.Since.After(u.Since)) {
			u.Ultracode = rec
		} else if u.Ultracode != (recordwire.Ultracode{}) {
			u.dirty = true
		}
	}
	return u
}

// persist writes the session's process observation into its record, the ultracode_process field alone, and only for a
// session Persona started (one with a record): the user's own sessions get no record, which would make them read as
// Persona's (their global hooks' reports would be dropped). Until the state is loaded it waits.
func (s Switches) persist(id string) {
	if s.records == nil {
		return
	}
	s.book.mu.Lock()
	u := s.locked(id)
	s.book.mu.Unlock()
	u.persistMu.Lock()
	defer u.persistMu.Unlock()
	s.book.mu.Lock()
	if !u.hydrated {
		u.dirty = true
		s.book.mu.Unlock()
		return
	}
	seen := u.Ultracode
	u.dirty = false
	s.book.mu.Unlock()
	s.records.SetUltracode(id, seen)
}
