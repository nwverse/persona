package assistantwire

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// ForContextViewHub uses a conversation reply reminder on hubs that build input notifications from a pending card
// without understanding its visual evidence. Use the receiving hub's handshake when replaying queued pushes too.
func (n Notification) ForContextViewHub(hello Hello) Notification {
	if hello.ContextViewPush || n.Kind != NotifyInput || n.Interaction == nil || len(n.Interaction.ContextView) == 0 {
		return n
	}
	interactionID := n.Interaction.ID
	n.Kind, n.Interaction, n.LinkCovered = NotifyReply, nil, false
	if strings.TrimSpace(n.RelatedKey) == "" {
		n.RelatedKey = "ix:" + interactionID
	}
	lang := i18n.Lang(hello.Locale).Or(i18n.Default)
	n.Title, n.Body = i18n.T(lang, "push.assistant_asks"), i18n.T(lang, "push.private_card")
	return n
}
