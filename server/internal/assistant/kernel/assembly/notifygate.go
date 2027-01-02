package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/notifygate"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NotifyGatePorts are the conversation, attention and track questions the notification decision gate asks beyond
// platform.Base and its direct collaborators. The exported alias names an unexported constructor record, keeping the
// composition API explicit without adding an exported-field record to the domain ratchet.
type NotifyGatePorts = notifyGatePorts

type notifyGatePorts struct {
	AttentionNow                 func(ctx context.Context) assistantwire.Attention
	ConversationSpace            func(ctx context.Context, id string) (space string, known bool)
	MainAndSupervisor            func(ctx context.Context) (main, supervisor string)
	OwnerSubscribedExternalWatch func(ctx context.Context, machine, session string, now time.Time) bool
	Origins                      func() *origins.Book
	Quotes                       *notifygate.Quotes
	Schedule                     func() *schedule.Component
	Tracks                       func(ctx context.Context) []notifygate.Track
}

// NewNotifyGate constructs the decision-rights gate on the root's narrow ports and direct collaborators. quiet is the
// Service's low-distraction override, and the two card sources and run lead stay the root's existing push policy
// values.
func NewNotifyGate(base platform.Base, p NotifyGatePorts, quiet *notifygate.Quiet, scheduledCard, ownerAskedCard string, runLead time.Duration) *notifygate.Component {
	requirePorts("NewNotifyGate",
		portCheck{"Base", base != nil},
		portCheck{"Quiet", quiet != nil},
		portCheck{"AttentionNow", p.AttentionNow != nil},
		portCheck{"ConversationSpace", p.ConversationSpace != nil},
		portCheck{"MainAndSupervisor", p.MainAndSupervisor != nil},
		portCheck{"OwnerSubscribedExternalWatch", p.OwnerSubscribedExternalWatch != nil},
		portCheck{"Origins", p.Origins != nil},
		portCheck{"Quotes", p.Quotes != nil},
		portCheck{"Schedule", p.Schedule != nil},
		portCheck{"Tracks", p.Tracks != nil},
	)
	return notifygate.New(
		notifyGateHost{Base: base, notifyGatePorts: p},
		quiet, scheduledCard, ownerAskedCard, runLead,
		notifygate.WithCollaborators(p.Quotes, p.Schedule, p.Origins),
	)
}

type notifyGateHost struct {
	platform.Base
	notifyGatePorts
}

var _ notifygate.Host = notifyGateHost{}

func (h notifyGateHost) AttentionNow(ctx context.Context) assistantwire.Attention {
	return h.notifyGatePorts.AttentionNow(ctx)
}

func (h notifyGateHost) ConversationSpace(ctx context.Context, id string) (space string, known bool) {
	return h.notifyGatePorts.ConversationSpace(ctx, id)
}

func (h notifyGateHost) MainAndSupervisor(ctx context.Context) (main, supervisor string) {
	return h.notifyGatePorts.MainAndSupervisor(ctx)
}

func (h notifyGateHost) OwnerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool {
	return h.notifyGatePorts.OwnerSubscribedExternalWatch(ctx, machine, session, now)
}

func (h notifyGateHost) Tracks(ctx context.Context) []notifygate.Track {
	return h.notifyGatePorts.Tracks(ctx)
}
