package assistant

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const maxExitErrors = 256

// ExitError is the last unexpected failure of a conversation's assistant process. Rev and lastText identify the
// transcript state it belongs to; a newer answer clears it.
type ExitError struct {
	text     string
	kind     string
	rev      int64
	lastText string
	at       time.Time
}

// NewExitError clips an exit failure and binds it to the transcript state read before the owner lock.
func NewExitError(text, kind string, rev int64, lastText string) ExitError {
	return ExitError{text: textfmt.ClipText(strings.TrimSpace(text), 400), kind: kind, rev: rev, lastText: lastText, at: time.Now()}
}

// Text is the clipped failure text used by the exit push's identity check.
func (e ExitError) Text() string { return e.text }

// clearExitError forgets id's exit failure when a newer turn begins.
func (o *Owner) clearExitError(id string) {
	if id == "" {
		return
	}
	o.mu.Lock()
	delete(o.exitErrors, id)
	o.mu.Unlock()
}

// ClearExitErrorByProcess lets a live, current process clear its own failure. A stopped or superseded process's late
// output belongs to an earlier generation and must not clear a later process's error.
func (o *Owner) ClearExitErrorByProcess(p *Process) {
	if p == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !p.Stopped() && !p.Outlived() {
		delete(o.exitErrors, p.ID())
	}
}

// RememberExitError retains text unless another process owns id or a recovery chain still answers for it. Recoveries
// is locked before Owner, matching Next/Park and takeover.
func (o *Owner) RememberExitError(id string, source *Process, e ExitError) bool {
	if id == "" || e.text == "" {
		return false
	}
	recoveries := o.Recoveries()
	recoveries.mu.Lock()
	defer recoveries.mu.Unlock()
	if recoveries.byID[id] != nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if current := o.bySession[id]; current != nil && current != source || source != nil && source.Outlived() {
		return false
	}
	if o.exitErrors == nil {
		o.exitErrors = map[string]ExitError{}
	}
	o.exitErrors[id] = e
	for len(o.exitErrors) > maxExitErrors {
		var oldestID string
		var oldestAt time.Time
		for candidate, failure := range o.exitErrors {
			if oldestID == "" || failure.at.Before(oldestAt) {
				oldestID, oldestAt = candidate, failure.at
			}
		}
		delete(o.exitErrors, oldestID)
	}
	return true
}

// ExitErrorCurrent says the retained failure is still id's latest and no process or recovery has taken over.
func (o *Owner) ExitErrorCurrent(id, text string) bool {
	recoveries := o.Recoveries()
	recoveries.mu.Lock()
	defer recoveries.mu.Unlock()
	if recoveries.byID[id] != nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.bySession[id] == nil && o.exitErrors[id].text == text
}

// DecorateExitError applies id's retained failure to a session list row unless its transcript moved on.
func (o *Owner) DecorateExitError(s *proto.Session) {
	if s == nil || s.SessionID == "" {
		return
	}
	if s.Status == proto.StatusWorking {
		o.clearExitError(s.SessionID)
		return
	}
	id := s.SessionID
	o.mu.Lock()
	e, ok := o.exitErrors[id]
	if ok && s.Rev > e.rev && s.LastText != "" && s.LastText != e.lastText {
		delete(o.exitErrors, id)
		ok = false
	}
	o.mu.Unlock()
	if !ok || s.TurnError != "" {
		return
	}
	s.TurnError = e.text
	s.TurnErrorKind = e.kind
}

// ExitReason reads final diagnostics after the stderr reader has drained.
// A completed, interrupted or deliberately stopped turn needs no synthetic result.
func (p *Process) ExitReason(waitErr error, redact func(string) string) (text, kind string) {
	p.WaitStderr(200 * time.Millisecond)
	last := p.LastState()

	switch {
	case !last.Busy && last.TurnErr.Text != "" && p.CacheWarmTripped():
		// The result may have no corresponding transcript entry after the wedged proxy's CLI is recycled.
		text, kind = last.TurnErr.Text, string(last.TurnErr.Kind)
	case !last.Busy || last.TurnErr.Text != "" || last.Unread == nil && (p.Stopped() || last.StopReason != "" || last.Interrupted):
		return
	default:
		text, kind = ExitFailure(last.Unread, last.Stderr, waitErr, redact)
	}
	return text, kind
}

// The scheduler owns a strict task result after the node's bounded recovery. A generic Continue would run
// without the task's execution constraints. Keep the original failure text for the schedule and the user.
func ClassifyTaskTurnFailure(s *proto.Session) {
	if s.Status != proto.StatusIdle && s.Status != proto.StatusDone && s.Status != proto.StatusOffline {
		return
	}
	text := s.TurnError
	if text == "" && assistantwire.CutOff(s.LastText) {
		text = s.LastText
	}
	if text != "" && (s.TurnErrorKind == proto.TurnErrorTransient || s.TurnErrorKind == "" && modelretry.Temporary(text)) {
		s.TurnError, s.TurnErrorKind = text, proto.TurnErrorUser
	}
}
