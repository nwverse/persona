package localport_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localport"
)

func TestPageTitle(t *testing.T) {
	for page, want := range map[string]string{
		`<html><head><title>Vite + React</title></head>`: "Vite + React",
		"<TITLE lang=en>\n  My &amp; App\n</TITLE>":      "My & App",
		`<html><body>no title</body>`:                    "",
		"<title>" + strings.Repeat("长", 80) + "</title>": strings.Repeat("长", 60) + "…",
	} {
		if got := localport.PageTitle(page); got != want {
			t.Errorf("localport.PageTitle(%.30q) = %q, want %q", page, got, want)
		}
	}
}
