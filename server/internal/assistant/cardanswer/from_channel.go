package cardanswer

import (
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// FromChannel is r as the manager takes it for ix from chat channel ch, or why it does not, checked before the press or
// message that gave it is used up. Whatever ch itself offered, a card with fields it may not fill in and one to review in
// full (botcard.PermissionNeedsFullReview) are approved only in the app; a channel can still decline both.
func FromChannel(ch string, ix proto.Interaction, r proto.Resolution, maxMessageBytes int) (proto.Resolution, error) {
	declined := r.Allow != nil && !*r.Allow
	if len(ix.Fields) > 0 {
		if declined {
			r.Values = nil
		} else if r.Allow == nil || r.Always || !channel.CanSubmitPermissionFields(ch, ix) {
			return r, i18n.Err("assistant-channels_plugin.fill_in_app")
		}
	}
	if !EditedAnswerAllowed(ix, r, maxMessageBytes) {
		return r, ErrInvalidEditedAnswer
	}
	if err := ValidateSenderSelection(ix, r); err != nil {
		return r, err
	}
	if !declined && botcard.PermissionNeedsFullReview(ix) {
		return r, i18n.Err("assistant-feishu_cards.permission_review_in_app")
	}
	return r, nil
}
