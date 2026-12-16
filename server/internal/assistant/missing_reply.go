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

// Root side of the missingreply component (#7891); spawned/start/fleet call the forwards below.
func (s *Service) missingReply() *missingreply.Component {
	return missingreply.New(missingReplyHost{s, s, s})
}
func (s *Service) recoverMissingReply(ctx context.Context, m string, sess proto.Session) {
	s.missingReply().Recover(ctx, m, sess)
}
func (s *Service) rememberReplyInput(ctx context.Context, m, sid, id string, at time.Time) {
	s.missingReply().RememberInput(ctx, m, sid, id, at)
}
func (s *Service) recheckMissingReplies(ctx context.Context, m string, list []proto.Session, within time.Duration) {
	s.missingReply().Recheck(ctx, m, list, within)
}

type missingReplyHost struct {
	platform.Base
	platform.SessionLookup
	s *Service
}

var _ missingreply.Host = missingReplyHost{}

func (h missingReplyHost) AfterSettle(ctx context.Context, f func(context.Context, string, string), m, sid string) {
	h.s.afterSettle(ctx, f, m, sid)
}
func (h missingReplyHost) AppendFeedOnce(ctx context.Context, id, conv, kind, ref string, body any) (bool, error) {
	return h.s.appendFeedOnce(ctx, id, conv, kind, ref, body)
}
func (h missingReplyHost) HeldBy(ctx context.Context, m, sid string) *proto.Interaction {
	return h.s.heldBy(ctx, m, sid)
}
func (h missingReplyHost) HistorySource(ctx context.Context, m, method string, params, out any) error {
	return h.s.historySource(ctx, m, method, params, out)
}
func (h missingReplyHost) QueuedFor(id string) int { return h.s.queuedFor(id) }

// SendParams is start.go's sendParams, never the exported SendParams.
func (h missingReplyHost) SendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	return h.s.sendParams(ctx, p)
}
func (h missingReplyHost) ClaimReply(sid string, owner proto.Item) bool {
	return h.s.humanSent.claimReply(sid, owner)
}
