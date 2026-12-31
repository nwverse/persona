package i18n_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The words exist in every language, and are not another language's (a missing key falls back).
func TestTurnOverBackgroundWords(t *testing.T) {
	seen := map[string]i18n.Lang{}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := i18n.T(l, "rpc-errors."+proto.CodeTurnOverBackground)
		if got == "" || strings.Contains(got, "rpc-errors.") {
			t.Errorf("%s: no words: %q", l, got)
		}
		if other, dup := seen[got]; dup {
			t.Errorf("%s says the same as %s: a missing translation", l, other)
		}
		seen[got] = l
	}
}
