package assistant

import "context"

// The conversation attention's side of the root package (#7891): what the main conversation's silent-round unread
// cache (conversation_attention.go) asks of the rest of the assistant, in its own words.

// settingsMainRoute is the owner's main conversation and the machine its route goes to, as the settings say
// (Settings.Main, mainRouteMachine).
func (s *Service) settingsMainRoute(ctx context.Context) (session, machine string) {
	cfg := s.settings(ctx)
	return cfg.Main, cfg.mainRouteMachine()
}
