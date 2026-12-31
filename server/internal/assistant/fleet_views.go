package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only full publications reuse the view caches under sentMu. Live rows may need a timed republish.
func (s *Service) attachViews(views *fleetcountadapt.Views, machine string, list []proto.Session, archived bool) time.Time {
	cards, _ := s.visiblePendingCards()
	mutes := s.loadMutes(context.Background())
	cfg, cfgOK := s.cachedSettingsRead()

	facts := fleetinventory.ProtectionFacts{
		Main:          cfg.Main,
		Supervisor:    cfg.BackgroundSupervisor,
		MainTitle:     mainTitle,
		Pins:          cfg.Lists.Pins(),
		SettingsKnown: cfgOK,
	}
	s.fleet.rep.mu.RLock()
	facts.Profile = s.fleet.rep.profile
	facts.ReportReady = s.fleet.rep.got && !s.fleet.rep.stalePartial
	facts.Inbox = s.fleet.rep.inbox
	facts.OriginWork = s.fleet.rep.originWork
	facts.Sessions = s.fleet.rep.sessions
	s.fleet.rep.mu.RUnlock()

	return fleetinventory.AttachViews(
		views, machine, list, archived, time.Now(), cards,
		fleetinventory.MuteSnapshot{Sessions: mutes.Sessions, Spaces: mutes.Spaces, Allowed: mutes.Allowed},
		s.agentPrefs(),
		func(id string) (time.Time, bool) { return s.fleet.list.LastUserMessage(machine, id) },
		facts,
	)
}

func (s *Service) attachArchivedViews(machine string, rows []proto.Session) {
	s.attachViews(&s.fleet.archViews, machine, rows, true)
}

func (s *Service) projectSupervision(list []proto.Session) {
	s.fleet.rep.mu.RLock()
	defer s.fleet.rep.mu.RUnlock()
	fleetinventory.ProjectSupervision(list, s.fleet.rep.originWork, s.fleet.rep.sessions)
}
