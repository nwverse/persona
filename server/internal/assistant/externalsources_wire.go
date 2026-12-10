package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of the external sources (#7891): what the external source routes and tools, the watch_source tool
// and the watch routes (external_sources.go, external_sources_tools.go, external_sources_durable.go,
// external_watch_tools.go, external_watches_routes.go) read of the rest of the assistant, each narrowed to the values
// they use, so that they name no root type: not the Settings, the direction book, a to-do or a track.

// externalSourcesDirection is the direction id in the direction book: its name, whether the book has it, and whether
// the book could be read (directions.go).
func (s *Service) externalSourcesDirection(ctx context.Context, id string) (name string, exists, loaded bool) {
	book := &s.directions
	book.mu.Lock()
	defer book.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return "", false, false
	}
	d := book.m[id]
	if d == nil {
		return "", false, true
	}
	return d.Name, true, true
}

// externalSourcesLeaders are the directions the saved settings name (Settings.Leaders); false when the settings could
// not be read.
func (s *Service) externalSourcesLeaders(ctx context.Context) ([]string, bool) {
	saved, ok := s.savedSettings(ctx)
	return saved.Leaders, ok
}

// externalSourcesMainOn says whether session on machine is the main conversation, on the machine the saved settings
// route it to.
func (s *Service) externalSourcesMainOn(ctx context.Context, machine, session string) bool {
	saved, ok := s.savedSettings(ctx)
	return ok && saved.Main == session && s.sameMachine(machine, s.effective(ctx, saved).mainRouteMachine())
}

// externalSourcesTodoTitle is the title of to-do id as it is now; false when there is no such to-do.
func (s *Service) externalSourcesTodoTitle(id string) (string, bool) {
	t, ok := s.todoNow(id)
	return t.Title, ok
}

// externalSourcesTrackTitle is the title of the registered track slug, archived or not; false when there is none.
func (s *Service) externalSourcesTrackTitle(ctx context.Context, slug string) (string, bool) {
	entry, ok := s.trackEntryOf(ctx, slug)
	return entry.Title, ok
}

// externalSourcesOwnerTurnTexts are the words of the latest turn of (machine, session) that the owner verifiably sent
// (the schedule's VerifiedOwnerTurnTexts, #21455).
func (s *Service) externalSourcesOwnerTurnTexts(ctx context.Context, machine, session string) ([]string, bool) {
	return s.schedule().VerifiedOwnerTurnTexts(ctx, machine, session)
}

// externalSourcesToolsNamed are the MCP tools of these names, in the tool language.
func (s *Service) externalSourcesToolsNamed(ctx context.Context, names ...string) []proto.Tool {
	return localizedMCPTools(toolsNamed(names), s.toolLanguage(ctx))
}

// externalSourcesCardWait is how long a change's approval card waits for the user (settingCardWait, which tests
// shorten).
func (s *Service) externalSourcesCardWait() time.Duration { return settingCardWait }

// broadcastWatchesChanged tells the apps that the watch rules changed.
func (s *Service) broadcastWatchesChanged(ctx context.Context) {
	s.broadcastEvent(ctx, assistantwire.ExternalWatchesChangedEvent{Type: assistantwire.EventExternalWatchesChanged})
}
