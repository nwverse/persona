package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
)

// The root's side of urgent calls (urgent_call.go, urgent_call_loop.go, urgent_call_tool.go): the hub's call.ring
// and its tools-changed message, and the narrow reads urgent calls make of the rest of the package — whether a text
// leaving a conversation or its track is redacted, the main conversation a test call rings for, the card source a
// call's push carries, and the chat channels' copy of a matter that did not ring.

// CallRing is call.ring: the hub rings the owner's phones once.
func (b *BusHub) CallRing(ctx context.Context, c assistantwire.CallRing) (assistantwire.CallRingResult, error) {
	res, err := buswire.Call(ctx, b.client, assistantwire.CallRingMethod, assistantwire.CallRingRequest{Call: c})
	return res, busError(err)
}

// urgentRinger is the hub's call.ring; nil for a hub without it, which rings nothing.
func (s *Service) urgentRinger() callRinger {
	r, _ := s.hub.(callRinger)
	return r
}

// urgentToolsChanged tells the hub the assistant's tools changed (urgent_call comes with the switch): it asks for
// them again, and conversations the node starts from then on list them.
func (s *Service) urgentToolsChanged() {
	if err := s.hub.Tell(assistantwire.EventToolsChanged, map[string]any{}); err != nil {
		s.logf("assistant: %s: %v", assistantwire.EventToolsChanged, err)
	}
}

// urgentExitRedacts: text leaving conversation sid in space says only that there is news (exitPolicy).
func (s *Service) urgentExitRedacts(ctx context.Context, text, sid, space string) bool {
	return s.exitPolicy(ctx, text, sid, space).Redact
}

// urgentTrackRedacts: space's track redacts what leaves it, whatever the words (trackPolicy).
func (s *Service) urgentTrackRedacts(ctx context.Context, space string) bool {
	return s.trackPolicy(ctx, space).Redact
}

// urgentMainConversation is the assistant's machine and main conversation, which a test call rings for.
func (s *Service) urgentMainConversation(ctx context.Context) (machine, conversation string) {
	set := s.settings(ctx)
	return set.MachineID, set.Main
}

// urgentCard is ctx with the urgent call's card source (card_layers.go), which a call's push carries.
func (s *Service) urgentCard(ctx context.Context) context.Context {
	return withCard(ctx, cardUrgentCall)
}

// urgentChannelsCopied copies a matter that did not ring to the chat channels (channelsCopied).
func (s *Service) urgentChannelsCopied(machine, session, title, body string) {
	s.channelsCopied(machine, session, title, body)
}
