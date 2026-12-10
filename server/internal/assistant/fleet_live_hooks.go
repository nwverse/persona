package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

// The fleet's live content's entry points that only the root's tests take: they run it through a whole Service, or
// a round of their own. Each goes when the last test that needs it moves next to the live content.

// fleetSnapshot computes the fleet from every machine's sessions and the pending interactions.
func (s *Service) fleetSnapshot() assistantwire.FleetState {
	agents, ixs, _ := s.fleetInputs()
	l := s.lang(context.Background())
	s.fleet.live.book.roundMu.Lock()
	defer s.fleet.live.book.roundMu.Unlock()
	return s.fleet.live.book.round.buildFleet(l, agents, ixs)
}

// liveFleetInputs is fleetInputs.
func (s *Service) liveFleetInputs() ([]fleetInput, []proto.Interaction, map[string]bool) {
	return s.fleetInputs()
}

// liveFleetInputsInto is fleetInputsInto.
func (s *Service) liveFleetInputsInto(kept map[string][]proto.Session) ([]fleetInput, []proto.Interaction, map[string]bool) {
	return s.fleetInputsInto(kept)
}

// liveFleetInputsForRound is fleetInputsForRound.
func (s *Service) liveFleetInputsForRound(kept map[string][]proto.Session, quiet *[]fleetInput) ([]fleetInput, []proto.Interaction, map[string]bool) {
	return s.fleetInputsForRound(kept, quiet)
}

// liveTellLive is tellLive.
func (s *Service) liveTellLive(st assistantwire.FleetState) { s.tellLive(st) }

// liveBuildFleet is buildFleet.
func liveBuildFleet(agents []fleetInput, ixs []proto.Interaction) assistantwire.FleetState {
	return buildFleet(agents, ixs)
}

// liveBuildFleetIn is buildFleetIn.
func liveBuildFleetIn(l i18n.Lang, agents []fleetInput, ixs []proto.Interaction) assistantwire.FleetState {
	return buildFleetIn(l, agents, ixs)
}

// liveLinkAttention is linkAttention.
func liveLinkAttention(l i18n.Lang, agents []fleetInput, ixs []proto.Interaction, told map[string]bool) link.Attention {
	return linkAttention(l, agents, ixs, told)
}

// liveRoundHidingIntroduced is a round that leaves out agent-introduced unread rows, as the setting does.
func liveRoundHidingIntroduced() *fleetRound { return &fleetRound{hideAgentIntroducedUnread: true} }

// liveBuildRound is the round's buildFleet.
func (r *fleetRound) liveBuildRound(l i18n.Lang, agents []fleetInput, ixs []proto.Interaction) assistantwire.FleetState {
	return r.buildFleet(l, agents, ixs)
}

// liveLinkAndCounts is the round's linkAndCounts.
func (r *fleetRound) liveLinkAndCounts(l i18n.Lang, agents []fleetInput, ixs []proto.Interaction, told map[string]bool, quiet []fleetInput, todos opt.Option[assistantwire.TodoCounts]) (link.Attention, assistantwire.CountsView) {
	return r.linkAndCounts(l, agents, ixs, told, quiet, todos)
}
