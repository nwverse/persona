package extension

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
)

// ComposePrompt validates the narrow composer link an extension page may open for one of its own quick prompts.
func ComposePrompt(raw string) (id, text string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User != nil {
		return "", "", false
	}
	if !compat.IsAppScheme(strings.ToLower(u.Scheme)) {
		return "", "", false
	}
	if !strings.EqualFold(u.Host, "compose") || (u.Path != "" && u.Path != "/") || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", "", false
	}
	q := u.Query()
	ids, hasID := q["prompt"]
	texts, hasText := q["text"]
	if !hasID || !hasText || len(ids) != 1 || len(texts) != 1 || len(q) != 2 {
		return "", "", false
	}
	id, text = ids[0], texts[0]
	if id == "" || utf8.RuneCountInString(id) > 64 || strings.ContainsAny(id, " \t\r\n") {
		return "", "", false
	}
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 8000 {
		return "", "", false
	}
	return id, text, true
}
