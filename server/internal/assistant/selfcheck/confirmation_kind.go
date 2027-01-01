package selfcheck

import "github.com/nwverse/persona/server/internal/i18n"

// ConfirmationKind labels an approval kind in the owner's language, falling back to "unknown" for a kind without a
// translation. The confirmation metrics report and the self-check lines share it.
func ConfirmationKind(l i18n.Lang, kind string) string {
	key := "assistant-confirmations.kind_" + kind
	if !i18n.Has(key) {
		key = "assistant-confirmations.kind_unknown"
	}
	return i18n.T(l, key)
}
