package hub

import "github.com/nwverse/persona/server/internal/i18n"

// The built-in assistant's roster name is seeded as the literal Chinese word for "assistant"
// (assistant_process.go / setup_manager.go): the hub's source language was Simplified Chinese and the seed never
// followed the install or UI language. Existing hubs keep that stored name, so the roster projection presents the
// localized default for a request language while the stored value is still the untouched seed.
//
// Only that one seeded literal is treated as the untouched default. A name the owner chose themselves — including a
// custom name that happens to read "Assistant" or "アシスタント" — is stored differently and passes through unchanged
// in every language.
var builtinAssistantDefaultNames = map[string]struct{}{
	"助手": {}, // i18n-ignore: the seeded default name matched in older hubs' bus identity rows
}

// managerDisplayName projects a manager's name for the request language. For the built-in manager whose stored name is
// still the untouched system default, it returns the localized default (hub-managers.builtin_assistant_name); every
// other name — the owner's own choice, or a non-built-in manager — is returned as stored.
func managerDisplayName(l i18n.Lang, builtin bool, name string) string {
	if builtin {
		if _, ok := builtinAssistantDefaultNames[name]; ok {
			return i18n.T(l, "hub-managers.builtin_assistant_name")
		}
	}
	return name
}
