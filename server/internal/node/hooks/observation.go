package hooks

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// PaneEvents is the binding and session ownership side of live reports.
type PaneEvents interface {
	DrivesPane(string) bool
	BindPaneSeen(string, string, func() time.Time)
	NoteSessionStart(string, string)
	ResumeOnSessionStart(string, string)
}
type ReportSessions interface {
	MaskedPane(string, string) bool
	Blocked(string, string) bool
	HasRecord(string) bool
	RememberTranscript(hookwire.Input)
}
type Observation struct {
	state    *State
	panes    PaneEvents
	sessions ReportSessions
	facts    CloseoutFacts
}

func (s *State) Observation(panes PaneEvents, sessions ReportSessions, facts CloseoutFacts) Observation {
	return Observation{s, panes, sessions, facts}
}

// TakesReport excludes sessions already covered by their own hooks.
func (o Observation) TakesReport(in hookwire.Input) bool {
	id := string(in.SessionID)
	return nodeclient.ValidSessionID(id) && ReportedEvent(in) && !o.sessions.HasRecord(id) && !o.facts.IsAssistant(in)
}
func (o Observation) accepts(req nodeclient.Request, in hookwire.Input) bool {
	id := string(in.SessionID)
	if o.sessions.MaskedPane(req.Pane, id) || o.sessions.Blocked(id, in.Cwd) {
		return false
	}
	return !req.ReportOnly || o.TakesReport(in)
}
func (o Observation) Replay(req nodeclient.Request, in hookwire.Input, at time.Time) (string, bool) {
	if !o.accepts(req, in) {
		return "", false
	}
	stop := o.state.turns.Record(req, in, at)
	if !req.ReportOnly && o.panes.DrivesPane(req.Pane) && !o.state.ahead.PaneTaken(req.Pane) {
		o.panes.BindPaneSeen(req.Pane, string(in.SessionID), func() time.Time { return at })
	}
	o.sessions.RememberTranscript(in)
	return stop, true
}
