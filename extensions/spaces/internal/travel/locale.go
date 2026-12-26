package travel

import (
	"embed"
	"encoding/json"
	"strings"
)

//go:embed l10n/*.json
var resources embed.FS

var labels = func() map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		data, err := resources.ReadFile("l10n/" + language + ".json")
		if err != nil {
			panic(err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(data, &catalog); err != nil {
			panic(err)
		}
		out[language] = catalog
	}
	return out
}()

func Label(locale, key string) string {
	language, _, _ := strings.Cut(strings.ReplaceAll(strings.ToLower(locale), "_", "-"), "-")
	switch language {
	case "zh":
		language = "zh-Hans"
	case "ja":
	default:
		language = "en"
	}
	return labels[language][key]
}
