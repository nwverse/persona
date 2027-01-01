// Package confirm owns the authorization decision before a suggested reply or Agent start is consumed: fresh
// configuration, the owner-edit veto and the reply-policy transition fence. The ledger and reply gates keep their
// state; this package only orders those reads and checks as one decision.
//
//persona:layer application
package confirm

import (
	"context"
	"reflect"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Authorize reads the rules a confirmed reply or Agent start goes by and judges the user's own text under them. The
// edit veto runs before consuming any card or reserving a send, and a second fresh read closes a policy transition
// during its model call. A veto that is to be recorded on the reply comes back as judgeErr.
func Authorize(ctx context.Context, book *ledger.Book, gates *assist.ReplyGates,
	freshConfig func(context.Context) (assistantwire.InboxConfig, error),
	id string, version int, action string, text *string, full bool, p ledger.ConfirmPreview,
) (cfg assistantwire.InboxConfig, judged *record.InboxReplyPolicySnapshot, judgeErr error, out record.InboxItem, err error) {
	unread := func(fallback error) error {
		if !full {
			return requestrole.ErrAnswerOnly
		}
		return fallback
	}
	before, readErr := freshConfig(ctx)
	if readErr != nil {
		err = unread(record.ErrReplyPolicyBlocked)
		return
	}
	if item, hidden := book.Excluded(id, before.Visibility); hidden {
		out, err = item, record.ErrCannotReply
		return
	}
	legacy, refusal := inboxsend.IsLegacyReplyPolicyConfig(before.ReplyPolicy), record.ErrReplyPolicyBlocked
	if legacy {
		refusal = record.ErrReplyPolicyDenied
		judgeErr = gates.VetoEdited(ctx, id, assist.NewEdit(version, action, text), before.ReplyPolicy)
	} else if subject, edited := p.Edited(); edited {
		if policy := record.CompileReplyPolicy(before.ReplyPolicy); book.PolicyCovers(id, policy) {
			judged, judgeErr = gates.GateSend(ctx, policy, subject, strings.TrimSpace(*text))
		}
	}
	if cfg, readErr = freshConfig(ctx); readErr != nil {
		err = unread(refusal)
		return
	}
	moved, item, hidden := book.RulesMoved(id, ledger.NewReplyRules(before.ReplyPolicy, before.Visibility),
		ledger.NewReplyRules(cfg.ReplyPolicy, cfg.Visibility))
	switch {
	case hidden != nil:
		out, err = item, hidden
	case legacy && judgeErr != nil:
		err = judgeErr
	case judgeErr != nil && p.Reply() && !moved && record.CompileReplyPolicy(cfg.ReplyPolicy).Enabled() &&
		reflect.DeepEqual(before.ReplyPolicy, cfg.ReplyPolicy):
		// the refusal is recorded on the reply's attempt
	case judgeErr != nil || moved || book.AgentRefused(id, version, cfg.ReplyPolicy):
		err = refusal
	}
	return
}
