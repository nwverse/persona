package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const speechSetupPath = "/api/v1/extensions/-/speech-setup"

// speechSetupIn is GET /api/v1/extensions/-/speech-setup in language l, decoded strictly.
func speechSetupIn(t *testing.T, mux http.Handler, l i18n.Lang, token string) extwire.SpeechSetup {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, speechSetupPath, nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept-Language", string(l))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("speech setup: %d %s", w.Code, w.Body)
	}
	var out extwire.SpeechSetup
	dec := json.NewDecoder(strings.NewReader(w.Body.String()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("speech setup: %v in %s", err, w.Body)
	}
	return out
}

// The meetings offer follows the built-in Volcengine extension and the assistant's choice (#23457): the steps and the
// key while it has none (turning it on first while it is off), in the request's language; its settings once it has a
// key and meetings use another service; nothing once meetings use it, or once the hub transcribes.
func TestSpeechSetupMeetingsOffer(t *testing.T) {
	h, svc, choice := volcHub(t)
	volc := needsVolcModule(t)
	_ = svc
	mux := h.routes()
	tok := h.cfg.Token
	base := "/api/v1/extensions/volc/-/"

	// Off, no key: the three steps, the key, turned on first; calls have no running voice extension.
	got := speechSetupIn(t, mux, i18n.En, tok)
	o := got.Meetings.Offer
	if got.Meetings.Ready || got.Calls.Ready || o == nil || string(o.Extension) != volc.ExtensionID || o.Secret != volc.SecretKey ||
		!o.EnableFirst || len(o.Steps) != 3 || o.Steps[0].URL != volcConsoleURL || o.Steps[1].URL != volcKeysURL || o.Steps[2].URL != "" ||
		o.Action != i18n.T(i18n.En, "hub-volc_extension.setup_action_key") || o.Name != "Volcengine Speech" {
		t.Fatalf("off, no key: %+v", got)
	}
	// In the request's language.
	ja := speechSetupIn(t, mux, i18n.Ja, tok).Meetings.Offer
	if ja == nil || ja.Title != i18n.T(i18n.Ja, "hub-volc_extension.setup_meetings_title") || ja.Title == o.Title ||
		ja.Steps[0].LinkLabel != i18n.T(i18n.Ja, "hub-volc_extension.setup_step_service_link") {
		t.Fatalf("ja: %+v", ja)
	}

	// On, no key yet: the same offer, nothing to turn on.
	if code, out := call(t, mux, "PUT", base+"enabled", tok, `{"enabled": true}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitVoiceStatus(t, h, volc.ExtensionID, extensionNeedsSetup)
	if o := speechSetupIn(t, mux, i18n.En, tok).Meetings.Offer; o == nil || o.EnableFirst || o.Secret != volc.SecretKey {
		t.Fatalf("on, no key: %+v", o)
	}

	// A key, meetings on another service: its settings, no steps, no key asked for.
	waitLong(t, "the program to run", func() bool {
		hp := h.extensions.get(volc.ExtensionID)
		return hp != nil && hp.proc != nil && hp.healthy(context.Background())
	})
	if code, out := call(t, mux, "PUT", base+"secrets/key", tok, `{"value": "test-key-0123456789"}`); code != 200 {
		t.Fatalf("key: %d %v", code, out)
	}
	o = speechSetupIn(t, mux, i18n.En, tok).Meetings.Offer
	if o == nil || o.Secret != "" || len(o.Steps) != 0 || o.EnableFirst || o.Action != i18n.T(i18n.En, "hub-volc_extension.setup_action_use") {
		t.Fatalf("keyed, not used: %+v", o)
	}

	// Meetings use it but the hub cannot transcribe now: set up, failing; the meeting's own words say why.
	choice.Extension = volcRef(h.modules())
	if got := speechSetupIn(t, mux, i18n.En, tok); got.Meetings.Ready || got.Meetings.Offer != nil {
		t.Fatalf("used, not ready: %+v", got.Meetings)
	}
	// Ready: nothing to offer.
	choice.Ready = true
	if got := speechSetupIn(t, mux, i18n.En, tok); !got.Meetings.Ready || got.Meetings.Offer != nil {
		t.Fatalf("ready: %+v", got.Meetings)
	}
	// Ready on another service with no Volcengine key: still nothing to offer.
	choice.Extension = ""
	if got := speechSetupIn(t, mux, i18n.En, tok); !got.Meetings.Ready || got.Meetings.Offer != nil {
		t.Fatalf("ready elsewhere: %+v", got.Meetings)
	}
}

// Without an assistant that answers, meetings are not known to be ready and nothing is offered; the route is for full
// credentials only, so an extension token is refused whatever it was granted.
func TestSpeechSetupWithoutAssistantAndForExtensions(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	if got := speechSetupIn(t, mux, i18n.En, h.cfg.Token); got.Meetings.Ready || got.Meetings.Offer != nil || got.Calls.Ready {
		t.Fatalf("%+v", got)
	}
	for _, tok := range []string{
		h.extTokens.issue("speech-demo", "Speech Demo", []string{extension.ScopeNotify}),
		h.extTokens.issueAll("speech-demo", "Speech Demo"),
	} {
		if code, _ := call(t, mux, http.MethodGet, speechSetupPath, tok, ""); code != http.StatusForbidden && code != http.StatusUnauthorized {
			t.Fatalf("extension token: want it refused, got %d", code)
		}
	}
}
