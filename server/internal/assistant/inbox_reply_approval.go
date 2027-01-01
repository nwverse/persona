package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// replyApprovalNotify sends the hub's push for one overdue Inbox draft.
type replyApprovalNotify struct{ s *Service }

func (n replyApprovalNotify) NotifyOverdue(ctx context.Context, itemID string, version int, _, body, conversation string) error {
	_, err := n.s.hub.NotifyRequest(ctx, NotifyRequest{Notification: Notification{
		ID: fmt.Sprintf("inbox-reply-%s-%d", itemID, version), Kind: NotifyPush,
		Title: n.s.outboundText(ctx, "approval_title", nil), Body: body,
		SessionID: conversation, GateClass: assistantwire.PushGateDecision}})
	return err
}

// checkInboxReplyApprovals is the supervision tick: old drafts become urgent and their owner is notified once.
func (s *Service) checkInboxReplyApprovals(ctx context.Context, now time.Time) {
	s.inboxSenders().CheckApprovals(ctx, now, replyApprovalNotify{s})
}
