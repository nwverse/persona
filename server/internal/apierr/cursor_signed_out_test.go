package apierr

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The node words an expired Cursor sign-in in its own default language; the hub words it in the reader's.
func TestCursorSignedOutIsWordedForTheReader(t *testing.T) {
	err := &rpc.Error{Code: "cursor_acp_auth_required", Message: "node text", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		body := CallBodyFor(lang, "Mac", err)
		if body["error"] != i18n.T(lang, "rpc-errors.assistant_cursor_signed_out") || body["delivered"] != "none" || body["retryable"] != false {
			t.Fatalf("%s: %v", lang, body)
		}
	}
}
