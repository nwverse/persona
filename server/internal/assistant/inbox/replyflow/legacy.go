package replyflow

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (f *Flow) RouteLegacy(ctx context.Context, id, text, clientID string, fromCard, followDirect, full bool, mailUID *uint32, mailVersion *string, expectedVersion int, changes []assistantwire.DocChange) (record.InboxItem, bool, error) {
	if SendOnly(ctx) || !followDirect && !fromCard {
		return record.InboxItem{}, false, nil
	}
	b := f.book
	guard := inboxcontext.ReplyGuardFrom(ctx)
	old := b.OldReply(id, text, changes, guard.Binds)
	g := old.Draft()
	if old.InDoubt() {
		return old.Item(), true, record.ErrReplyInDoubt()
	}
	if target, sent := old.Sent(); sent {
		// A checked retry is the same completed operation only when its expectations match the original proposal.
		if (mailUID != nil || mailVersion != nil) &&
			(target == nil || mailUID != nil && *mailUID != target.UID || mailVersion != nil && *mailVersion != target.Version) {
			return old.Item(), true, record.ErrMailReplyTargetChanged
		}
		return old.Item(), true, nil
	}
	if guard != nil {
		if now, refused := f.Guard(ctx, guard, id); refused != nil {
			if r, ok := f.leases.Load(id); ok && guard.DeliveredAfterWait(r, clientID, text, changes) {
				return now, true, nil
			}
			return now, true, refused
		}
	}
	workbench := fromCard && strings.HasPrefix(clientID, "feishu-workbench-")
	if g == nil && !workbench && !old.AnyRejected() {
		return record.InboxItem{}, false, nil
	}
	var selectedSenderKey proto.SenderKey
	if sel := senders.FromContext(ctx); sel != nil {
		selectedSenderKey = sel.Key()
	}
	if g != nil && (g.ReplyPublicationFailed || g.ReplyPublicationPending) {
		// This mirror never completed publication. Keep it on the suggestion denial path even if policy scope later
		// changes; falling through would reclassify its model text as an owner-authored direct reply.
		out, err := f.host.ActSuggestion(ctx, id, g.Version, text, clientID, changes, selectedSenderKey, full)
		return out, true, err
	}
	cfg, err := f.host.FreshConfig(ctx)
	if err != nil {
		return record.InboxItem{}, true, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	if !record.ReplyPolicySourcesApply(cfg.ReplyPolicy, old.Sources()) {
		return record.InboxItem{}, false, nil
	}
	if g == nil && old.Rejected(text) {
		// Rejection on another device removed the mirror, not its model provenance. Only different owner-authored text
		// may use the direct legacy path; no exact rejected on-demand draft can be revived as one.
		return record.InboxItem{}, true, record.ErrReplyPolicyDenied
	}
	if g != nil && (mailUID != nil || mailVersion != nil) {
		target := g.MailTarget
		if target == nil {
			return record.InboxItem{}, true, record.ErrMailReplyTargetChanged
		}
		mailOK := inboxsend.NewMailTarget(&target.UID, &target.Version).Matches(mailUID, mailVersion)
		if !mailOK {
			return record.InboxItem{}, true, record.ErrMailReplyTargetChanged
		}
	}
	if workbench {
		switch {
		case g == nil:
			return record.InboxItem{}, true, record.ErrSuggestionStale
		case expectedVersion == 0:
			if !old.ReadBack(text) {
				return record.InboxItem{}, true, record.ErrSuggestionStale
			}
		case g.Version != expectedVersion:
			return record.InboxItem{}, true, record.ErrSuggestionStale
		}
	}
	if g == nil {
		return record.InboxItem{}, false, nil
	}
	out, err := f.host.ActSuggestion(ctx, id, g.Version, text, clientID, changes, selectedSenderKey, full)
	return out, true, err
}
