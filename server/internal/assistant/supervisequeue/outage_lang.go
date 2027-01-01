package supervisequeue

import "github.com/nwverse/persona/server/internal/i18n"

// OutageLang is the language an outage notice is written in for the answer language called language.
func OutageLang(language string) i18n.Lang {
	switch language {
	case "English":
		return i18n.En
	// i18n-ignore: language identifier returned by answerLanguage
	case "Japanese", "日本語":
		return i18n.Ja
	default:
		return i18n.ZhHans
	}
}
