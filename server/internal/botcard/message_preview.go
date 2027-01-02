package botcard

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	MaxMessagePreviewRunes    = 2500 // runes of one outbound message preview shown in a Feishu card
	MaxPermissionSummaryRunes = 2500 // runes of a permission's summary shown in a Feishu card
	MaxEditInputRunes         = 1000 // matches botcard.Input max_length (Feishu Card 2.0 input cap)
)

// PermissionSummaryCapped reports whether an outward permission card that is not an exact
// owner-action proposal carries a Summary longer than MaxPermissionSummaryRunes. Such a card
// clips the summary and must be reviewed in the app rather than approved from the card.
func PermissionSummaryCapped(ix proto.Interaction) bool {
	return ix.IsOutwardCard() && !(ix.OwnerProposal && ix.ApprovalBatchID != "") &&
		len([]rune(strings.TrimSpace(ix.Summary))) > MaxPermissionSummaryRunes
}

// OutwardBodyFullyVisible reports whether the Feishu card can show the complete
// body an outward write will send. Non-outward cards and exact owner proposals
// (which show their complete arguments unclipped in Summary) keep their existing
// behavior. An over-long summary that the card clips, an upstream-truncated
// preview and a preview whose non-empty body exceeds MaxMessagePreviewRunes all
// fail; with no usable preview the card must carry editable text within
// MaxEditInputRunes. Rendering and the allow callback share this gate so a card
// whose body or summary was cut or missing cannot approve one click.
func OutwardBodyFullyVisible(ix proto.Interaction) bool {
	// An exact owner proposal shows its complete arguments in Summary, unclipped;
	// preparation refuses one that cannot be displayed in full.
	if !ix.IsOutwardCard() || (ix.OwnerProposal && ix.ApprovalBatchID != "") {
		return true
	}
	if PermissionSummaryCapped(ix) {
		return false
	}
	p := ix.MessagePreview
	if p != nil && p.Truncated {
		return false
	}
	if p != nil && strings.TrimSpace(p.Body) != "" {
		if len([]rune(p.Body)) > MaxMessagePreviewRunes {
			return false
		}
		return true
	}
	if strings.TrimSpace(ix.EditableText) == "" {
		return false
	}
	return len([]rune(ix.EditableText)) <= MaxEditInputRunes
}

// PermissionNeedsFullReview reports whether ix is a permission that may be approved only from the complete card in the
// app: it carries the manager's review floor, or a chat cannot show the whole body it sends. Every channel's buttons and
// typed answers, and the manager taking an answer from a channel, ask this one rule; declining needs no review. Any other
// kind of card is answered where it is asked, also an outward one: a question to publish a page says all in its text.
func PermissionNeedsFullReview(ix proto.Interaction) bool {
	if ix.Kind != proto.IxPermission {
		return false
	}
	return ix.RequiresReview || !OutwardBodyFullyVisible(ix)
}

// MessagePreviewMarkdown renders the canonical additive message preview: target, sender,
// subject, mentions, attachments, quoted reply and the full body or an explicit card_cap notice.
func MessagePreviewMarkdown(l i18n.Lang, p *proto.ApprovalMessagePreview) string {
	if p == nil {
		return ""
	}
	var meta []string
	target := strings.TrimSpace(p.TargetName)
	if target == "" {
		target = strings.TrimSpace(string(p.TargetID))
	}
	if target != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_target", i18n.Args{"target": target}))
	}
	sender := strings.TrimSpace(p.SenderLabel)
	if sender == "" {
		sender = strings.TrimSpace(p.SenderIdentity)
	}
	if sender == "" && p.SenderKey != "" {
		sender = string(p.SenderKey)
	}
	if sender != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_sender", i18n.Args{"sender": sender}))
	}
	if subject := strings.TrimSpace(p.Subject); subject != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_subject", i18n.Args{"subject": subject}))
	}
	if len(p.Mentions) > 0 {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_mentions", i18n.Args{"mentions": strings.Join(p.Mentions, ", ")}))
	}
	if len(p.Attachments) > 0 {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_attachments", i18n.Args{"attachments": strings.Join(p.Attachments, ", ")}))
	}
	reply := strings.TrimSpace(p.ReplyPreview)
	if reply == "" {
		reply = strings.TrimSpace(p.ReplyTo)
	}
	if reply != "" {
		meta = append(meta, i18n.T(l, "assistant-feishu_cards.message_preview_reply", i18n.Args{"reply": reply}))
	}
	body := p.Body
	knownLength := p.OriginalRunes
	unknownLength := p.Truncated && knownLength <= 0
	truncated := p.Truncated
	reason := strings.TrimSpace(p.TruncationReason)
	if r := []rune(body); len(r) > MaxMessagePreviewRunes {
		body = string(r[:MaxMessagePreviewRunes])
		truncated = true
		reason = proto.MessagePreviewTruncationCard
		if knownLength < len(r) {
			knownLength = len(r)
		}
	}
	if truncated && reason == "" {
		reason = proto.MessagePreviewTruncationCard
	}
	var b strings.Builder
	if len(meta) > 0 {
		b.WriteString(EscapeMarkdown(strings.Join(meta, "\n")))
		if strings.TrimSpace(body) != "" || truncated {
			b.WriteString("\n\n")
		}
	}
	if body != "" {
		b.WriteString(EscapeMarkdown(body))
	}
	if truncated {
		if knownLength > 0 && !unknownLength {
			b.WriteString(i18n.T(l, "assistant-feishu_cards.message_preview_truncated", i18n.Args{"reason": reason, "original": knownLength}))
		} else {
			b.WriteString(i18n.T(l, "assistant-feishu_cards.message_preview_truncated_unknown_length", i18n.Args{"reason": reason}))
		}
	}
	return b.String()
}
