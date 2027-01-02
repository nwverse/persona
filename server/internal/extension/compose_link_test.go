package extension

import (
	"strings"
	"testing"
)

func TestComposeLinkShape(t *testing.T) {
	for _, ok := range []struct{ raw, id, text string }{
		{"persona://compose?prompt=today&text=What%20happened%20today%3F", "today", "What happened today?"},
		{"persona://compose/?prompt=today&text=What%20happened%20today%3F", "today", "What happened today?"},
		{"jarvis://compose?prompt=today&text=What%20happened%20today%3F", "today", "What happened today?"},
		{"persona://compose?prompt=today%2Dplan&text=today-plan", "today-plan", "today-plan"},
	} {
		id, text, got := ComposePrompt(ok.raw)
		if !got || id != ok.id || text != ok.text {
			t.Errorf("%s: %q %q %v", ok.raw, id, text, got)
		}
	}
	for _, bad := range []string{
		"persona://compose", "persona://compose?prompt=", "persona://compose?prompt=a", "persona://compose?text=a",
		"persona://compose?prompt=%20", "persona://compose?prompt=a&text=", "persona://compose?prompt=a&text=%20%20",
		"persona://compose?prompt=a&text=a&x=1", "persona://compose/x?prompt=a&text=a",
		"persona://user:pass@compose?prompt=a&text=a", "persona://compose?prompt=a&text=a#x", "https://compose?prompt=a",
		"persona://compose?prompt=a&prompt=b&text=a",
		"persona://compose?prompt=" + strings.Repeat("a", 65) + "&text=a",
		"persona://compose?prompt=a&text=" + strings.Repeat("a", 8001),
	} {
		if id, text, ok := ComposePrompt(bad); ok {
			t.Errorf("%q: allowed as %q %q", bad, id, text)
		}
	}
}
