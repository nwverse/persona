package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// firstReplySendID is an internal ledger key. The first input can be vouched for by the
// hub's start request even though the node intentionally assigns it no client message ID.
const firstReplySendID = assistantwire.FirstMessageIDPrefix + "answer-again"

// The missing reply recovery's root side (#7891, internal/assistant/missingreply): the
// Service forwards still called by spawned.go/start.go/fleet_sessions.go, and its Host.

func (s *Service) missingReply() *missingreply.Component {
	return missingreply.New(missingReplyHost{s, s, s})
}
func (s *Service) recoverMissingReply(ctx context.Context, machine string, sess proto.Session) {
	s.missingReply().Recover(ctx, machine, sess)
}
func (s *Service) rememberReplyInput(ctx context.Context, machine, sid, id string, received time.Time) {
	s.missingReply().RememberInput(ctx, machine, sid, id, received)
}
func (s *Service) recheckMissingReplies(ctx context.Context, machine string, list []proto.Session, within time.Duration) {
	s.missingReply().Recheck(ctx, machine, list, within)
}

// missingReplyHost forwards the missingreply component to Service edges.
type missingReplyHost struct {
	platform.Base
	platform.SessionLookup
	s *Service
}

var _ missingreply.Host = missingReplyHost{}

func (h missingReplyHost) AfterSettle(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	h.s.afterSettle(ctx, settled, machine, sid)
}
func (h missingReplyHost) AppendFeedOnce(ctx context.Context, id, conversation, kind, ref string, body any) (bool, error) {
	return h.s.appendFeedOnce(ctx, id, conversation, kind, ref, body)
}
func (h missingReplyHost) HeldBy(ctx context.Context, machine, session string) *proto.Interaction {
	return h.s.heldBy(ctx, machine, session)
}
func (h missingReplyHost) HistorySource(ctx context.Context, machine, method string, params, out any) error {
	return h.s.historySource(ctx, machine, method, params, out)
}
func (h missingReplyHost) QueuedFor(id string) int { return h.s.queuedFor(id) }

// SendParams is start.go's sendParams, never the exported SendParams, which marks an app's message as the owner's.
func (h missingReplyHost) SendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	return h.s.sendParams(ctx, p)
}
func (h missingReplyHost) ClaimReply(sid string, owner proto.Item) bool {
	return h.s.humanSent.claimReply(sid, owner)
}
