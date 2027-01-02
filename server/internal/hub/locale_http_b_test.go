package hub

import (
	"testing"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Errors keep their Chinese Error() (logs, older paths) and read in a client's language when written to it; the ones
// with detail still match their kind.
func TestHTTPBErrorsLocalize(t *testing.T) {
	if got := i18n.Localize(sessioncache.ErrDeleteUnknown, i18n.Ja); got != "そのセッションはありません" {
		t.Fatalf("ja: %q", got)
	}
	if sessioncache.ErrDeleteUnknown.Error() != "没有这个会话" {
		t.Fatalf("Error() changed: %q", sessioncache.ErrDeleteUnknown.Error())
	}
}
