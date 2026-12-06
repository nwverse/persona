package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/cardtext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func interactionText(ix proto.Interaction) string { return cardtext.InteractionText(ix) }

func endedText(l i18n.Lang, status, fallback string) string {
	return cardtext.EndedText(l, status, fallback)
}

func resolutionText(l i18n.Lang, ix proto.Interaction, r proto.Resolution) string {
	return cardtext.ResolutionText(l, ix, r)
}

func answerText(l i18n.Lang, ix proto.Interaction, r proto.Resolution) string {
	return cardtext.AnswerText(l, ix, r)
}
