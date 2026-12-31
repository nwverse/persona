package fleetinventory

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ViewQuietPrefs is the Agents display-prefs surface view attachment needs. agentprefs.Component implements it; the
// interface is declared here so fleetinventory does not import the prefs package (it imports fleetinventory).
type ViewQuietPrefs interface {
	ApplySnoozes(machine string, list []proto.Session, now time.Time) time.Time
	ProjectQuietUnread(
		machine string,
		list []proto.Session,
		now time.Time,
		ownerMsgAt func(id string) (time.Time, bool),
		protectedAssistant func(id string) (protected bool, known bool),
	) time.Time
}

// MuteSnapshot is the hub-pushed mutes the list decoration reads (machine/session and machine/space keys).
type MuteSnapshot struct {
	Sessions []string
	Spaces   []string
	Allowed  []string
}

// ProtectionFacts are the read-only report and settings facts AssistantProtected decides from. The root reads them
// under the report lock and passes the values; the decision stays here, with no callback back into the Service.
type ProtectionFacts struct {
	Main          string
	Supervisor    string
	MainTitle     string
	Pins          []assistantwire.ConversationPin
	Profile       *assistantwire.Profile
	ReportReady   bool // the report snapshot was read and is not a stale partial one
	SettingsKnown bool
	Inbox         map[string]bool
	OriginWork    map[string]proto.WorkState
	Sessions      map[string]assistantwire.SessionView
}

// AttachViews attaches the view arrays for one machine's list: snooze and quiet-unread projection, supervision and
// mute flags, then the earliest due window of the snooze and quiet settle times. Archived rows take the mute flags
// only and never schedule a due window. cards are the pending interaction cards the views count.
func AttachViews(
	views *fleetcountadapt.Views,
	machine string,
	list []proto.Session,
	archived bool,
	now time.Time,
	cards []proto.Interaction,
	mutes MuteSnapshot,
	prefs ViewQuietPrefs,
	lastMessage func(id string) (time.Time, bool),
	facts ProtectionFacts,
) time.Time {
	if archived {
		views.Attach(list, func(sess *proto.Session) bool {
			return MutedAs(mutes.Sessions, mutes.Spaces, mutes.Allowed, machine, sess.SessionID, sess.SpaceName)
		}, cards)
		return time.Time{}
	}
	snoozeDue := prefs.ApplySnoozes(machine, list, now)
	ProjectSupervision(list, facts.OriginWork, facts.Sessions)
	views.Attach(list, func(sess *proto.Session) bool {
		return MutedAs(mutes.Sessions, mutes.Spaces, mutes.Allowed, machine, sess.SessionID, sess.SpaceName) || sess.IsSnoozedAt(now)
	}, cards)
	protected := func(id string) (bool, bool) {
		v, inBook := facts.Sessions[id]
		_, ow := facts.OriginWork[id]
		return AssistantProtected(
			id, facts.Main, facts.Supervisor, facts.MainTitle, facts.Pins, facts.Profile,
			facts.ReportReady, facts.SettingsKnown, inBook, facts.Inbox[id], ow, v,
		)
	}
	settleDue := prefs.ProjectQuietUnread(machine, list, now, lastMessage, protected)
	return EarliestDue(snoozeDue, settleDue)
}
