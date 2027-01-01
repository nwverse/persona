package integration_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
)

func TestFollowUpIntensitySetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newIntervalFixture(t, 0)
		f.manager()
		shows := func(view map[string]any, intensity, depth, mode string) {
			t.Helper()
			if view["supervision_intensity"] != intensity || view["supervision_review_depth"] != depth || view["auto_supervision_mode"] != mode {
				t.Errorf("the view shows %v, depth %v and mode %v, want %s, %s and %s", view["supervision_intensity"],
					view["supervision_review_depth"], view["auto_supervision_mode"], intensity, depth, mode)
			}
		}
		put := func(body string) map[string]any { t.Helper(); return putAssistantSettingsAPI(t, f.svc, body) }
		shows(getAssistantSettingsAPI(t, f.svc), "standard", "standard", "all")
		shows(put(`{"auto_supervision_mode":"outcomes"}`), "custom", "standard", "outcomes")
		shows(put(`{"supervision_intensity":"light"}`), "light", "light", "outcomes")
		shows(put(`{"notes":"unrelated"}`), "light", "light", "outcomes")
		shows(put(`{"auto_supervision_mode":"off"}`), "custom", "light", "off")
		shows(put(`{"supervision_intensity":"close"}`), "close", "close", "all")
		shows(put(`{"supervision_intensity":"standard"}`), "standard", "standard", "all")
		for _, body := range []string{`{"supervision_intensity":"custom"}`, `{"supervision_intensity":""}`, `{"supervision_intensity":"light","auto_supervision_mode":"all"}`} {
			rec := httptest.NewRecorder()
			f.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s: %d", body, rec.Code)
			}
		}
	})
}
