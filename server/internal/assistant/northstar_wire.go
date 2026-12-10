package assistant

import (
	"context"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The north star's side of the root package (north_star.go): the hub's report of an app's send, which the north star
// records beside what the rest of the root does with it; a send the manager refused before the hub had it; the facts a
// task's run opens with; the to-do a notify_user call names; and the command's hub.json and weekly readout.

// ConversationSent: how an app's message to one of the assistant's conversations went, as the hub sent it.
func (s *Service) ConversationSent(ctx context.Context, r ConversationSent) {
	outcome := outcomeFailed
	switch r.Outcome {
	case assistantwire.ConversationDelivered:
		outcome = outcomeOK
	case assistantwire.ConversationUnknown:
		outcome = outcomeUnknown
	}
	if outcome == outcomeFailed {
		s.availability().AvailOwnerFailed(r.MachineID, r.SessionID) // nothing was sent: no reply to wait for (availability/availability.go)
	}
	// A direction's notes block counts as given only once the node took the send (direction_notes.go).
	s.notesOwnerOutcome(ctx, r.SessionID, r.ClientMsgID, outcome != outcomeFailed)
	// Quiet messages kept for this conversation leave only once the node accepted the send (relay_later.go).
	s.relayLaterOwnerOutcome(ctx, r.SessionID, r.ClientMsgID, outcome == outcomeOK)
	// An exact decision choice typed in a supervisor conversation settles only once delivered (#13041).
	s.supervisorSettleOutcome(ctx, r)
	s.recordSend(ctx, r, outcome)
}

// appSendRefused: the manager refused an app's message to one of its conversations before the hub sent it
// (SendParams), so the hub never tells ConversationSent; it is a failed resume all the same.
func (s *Service) appSendRefused(machine, session string, err error) {
	s.availability().AvailOwnerFailed(machine, session) // availability/availability.go
	s.recordSendAsync(machine, session, "resume", originApp, false, outcomeFailed, errCode(err), err.Error())
}

// runFacts are the facts a task's run opens with: a routine with facts on has the briefing's (briefing.go), which open
// with the north star; a daily report (Task.Report, such as a dot's) has the north star's lines alone; any other task
// none. Without the briefing module (modules.go) a routine with facts on opens with none, and a daily report with the
// north star's lines alone, keeping no snapshot for a fallback.
func (s *Service) runFacts(ctx context.Context, t schedule.Task, now time.Time) string {
	switch {
	case !s.briefingOn():
		if t.Report {
			return s.northStarRunFacts(ctx, now)
		}
		return ""
	case t.Facts:
		return s.briefStart(ctx, t, now)
	case t.Report:
		return s.briefReportStart(ctx, t, now)
	}
	return ""
}

// northStarRunFacts is the north star's lines as a daily report's run is given them; "" without a database.
func (s *Service) northStarRunFacts(ctx context.Context, now time.Time) string {
	if _, ok := s.store().(northStarStore); !ok {
		return ""
	}
	return prompts.RenderNorthStarFacts(s.briefNorthStarAt(ctx, now, s.location(ctx)).lines(s.botLang(ctx)))
}

// northStarTodo is the id of the to-do a session works on, which a notify_user call's record names.
func (s *Service) northStarTodo(ctx context.Context, machine, session string) (string, bool) {
	t, ok := s.todoOfSession(ctx, machine, session)
	return t.ID, ok
}

// NorthStarCommand is `personad assistant north-star` (north_star_cli.go) on this machine's hub.json, with the weekly
// readout the root keeps (north_star_weekly.go).
func NorthStarCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return northStarCommandOn(ctx, args, stdout, stderr, northStarCommandRoot{})
}

// northStarCommandRoot answers the command from the root: hub.json's database and the weekly readout.
type northStarCommandRoot struct{}

func (northStarCommandRoot) HubDatabaseURL() (string, error) {
	cfg, err := readHubConfig()
	return cfg.DatabaseURL, err
}

func (northStarCommandRoot) Weekly(ctx context.Context, manager, hub *db.DB, date, tz string, now time.Time) (any, error) {
	return northStarWeeklyCommand(ctx, manager, hub, date, tz, now)
}
