package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtensionUIKeptAnswersByPlatform(t *testing.T) {
	h := newTestHub(t)
	const manager = "fixture-manager"
	const path = "/api/v1/extensions/-/ui?placement=nav_page"
	request := func(path, client string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		return r.WithContext(context.WithValue(r.Context(), requestClientKey{}, parseRequestClient(client)))
	}

	h.ext.kept = map[string]keptAnswer{}
	for client, body := range map[string]string{
		"":            "unfiltered",
		"ios-app/1":   "iOS",
		"macos-app/1": "Mac",
		"web/1":       "Web",
	} {
		h.ext.kept[keptAnswerKey(request(path, client), manager)] = keptAnswer{body: []byte(body)}
	}
	override := path + "&platform=ios"
	h.ext.kept[keptAnswerKey(request(override, "web/1"), manager)] = keptAnswer{body: []byte("explicit iOS")}
	for _, tc := range []struct {
		path, client, want string
		status             int
	}{
		{path, "", "unfiltered", http.StatusOK},
		{path, "ios-app/2", "iOS", http.StatusOK},
		{path, "watchos-widget/2", "iOS", http.StatusOK},
		{path, "macos-app/2", "Mac", http.StatusOK},
		{path, "desktop/1", "Web", http.StatusOK},
		{path, "android/1", "assistant_offline", http.StatusServiceUnavailable},
		{path, "unknown/1", "unfiltered", http.StatusOK},
		{override, "desktop/1", "explicit iOS", http.StatusOK},
		{override, "android/1", "explicit iOS", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		h.relayTo(w, request(tc.path, tc.client), false, manager)
		if w.Code != tc.status || w.Code == http.StatusOK && w.Body.String() != tc.want {
			t.Errorf("%s from %q -> %d %q, want %d %q", tc.path, tc.client, w.Code, w.Body, tc.status, tc.want)
		}
	}
}
