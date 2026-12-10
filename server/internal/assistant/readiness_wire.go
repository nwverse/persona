package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The readiness's side of the root package: what the main conversation's readiness (readiness.go) reads of the rest
// of the assistant, each as narrow as the readiness needs it, so that it names no root type.

// readinessMain is the main conversation as its machine lists it (decorated: its turn error read off its last words).
func (s *Service) readinessMain(ctx context.Context, machine, main string) (proto.Session, bool) {
	if main == "" {
		return proto.Session{}, false
	}
	var list []proto.Session
	if s.fleetOn() {
		if m, ok := s.fleetMachine(machine); ok {
			if sess, found := s.nodeSession(m.ID, main); found && m.isAssistant(sess) {
				// Readiness needs one headless conversation, not a decorated
				// and serialized copy of every coding session on the machine.
				list = s.decorateInventory(m.ID, []proto.Session{sess}, false)
			}
		}
	}
	if list == nil {
		list, _ = s.sessions(ctx, machine)
	}
	for _, sess := range list {
		if sess.SessionID == main {
			if text, kind := turnError(sess); text != "" && sess.TurnError == "" {
				sess.TurnError, sess.TurnErrorKind = text, kind
			}
			sess.TurnErrorCode = sessionTurnErrorCode(sess)
			putUpstreamTurn(&sess, s.upstreamMarks(machine))
			return sess, true
		}
	}
	return proto.Session{}, false
}

// readinessMainChat is the main conversation's machine and id as the settings hold them, and whether a main
// conversation was replaced (it answered long ago).
func (s *Service) readinessMainChat(ctx context.Context) (machine, conversation string, replaced bool) {
	v := s.settings(ctx)
	return v.MachineID, v.Main, len(v.Former) > 0
}

// readinessNodeAnnounced says machine's node announced capability (devices.Devices); false when the manager cannot
// ask.
func (s *Service) readinessNodeAnnounced(machine, capability string) bool {
	nodes, ok := s.physicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, capability)
}

// readinessTurnCode is the code of a turn error text (turnErrorCode, fleet.go).
func (s *Service) readinessTurnCode(text string) string { return turnErrorCode(text) }

// readinessSessionCode is the code of sess's turn error (sessionTurnErrorCode, fleet.go).
func (s *Service) readinessSessionCode(sess proto.Session) string { return sessionTurnErrorCode(sess) }

// readinessLatestTurnError is sess's turn error and its kind, whatever its state now (latestTurnError, fleet.go).
func (s *Service) readinessLatestTurnError(sess proto.Session) (text, kind string) {
	return latestTurnError(sess)
}

// readinessHistoryTimeout is the bound on a store write the readiness makes detached from its client (historyTimeout,
// which tests shorten).
func (s *Service) readinessHistoryTimeout() time.Duration { return historyTimeout }
