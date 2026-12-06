package apierr

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A home terminal asked of a computer whose engine keeps none (node/panes_home.go, #24420) is refused in the reader's
// language by its code; a request without a language keeps the node's words.
func TestHomeSpaceUnavailableSpeaksTheClientsLanguage(t *testing.T) {
	const words = "node words"
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rec := httptest.NewRecorder()
		body := call(t, langWriter{rec, lang}, rec, &rpc.Error{Code: "home_space_unavailable", Message: words})
		want := i18n.T(lang, "rpc-errors.home_space_unavailable")
		if want == "rpc-errors.home_space_unavailable" || body["error"] != want {
			t.Errorf("%s: error %q, want %q", lang, body["error"], want)
		}
		if rec.Code != http.StatusConflict || body["code"] != "home_space_unavailable" {
			t.Errorf("%s: %d %v", lang, rec.Code, body)
		}
	}
	rec := httptest.NewRecorder()
	if body := call(t, rec, rec, &rpc.Error{Code: "home_space_unavailable", Message: words}); body["error"] != words {
		t.Errorf("without a language: %v", body)
	}
}
