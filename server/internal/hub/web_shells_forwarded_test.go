package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWebShellRequestSecureThroughChainedProxies(t *testing.T) {
	cases := []struct {
		name   string
		header http.Header
	}{
		{
			name:   "X-Forwarded-Proto comma chain",
			header: http.Header{"X-Forwarded-Proto": {"https, http"}},
		},
		{
			name:   "X-Forwarded-Proto separate headers",
			header: http.Header{"X-Forwarded-Proto": {"https", "http"}},
		},
		{
			name:   "Forwarded comma chain",
			header: http.Header{"Forwarded": {"for=203.0.113.1;proto=https, for=198.51.100.2;proto=http"}},
		},
		{
			name:   "Forwarded separate headers",
			header: http.Header{"Forwarded": {"for=203.0.113.1;proto=https", "for=198.51.100.2;proto=http"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://app.example.test/overview", nil)
			req.Header = tc.header.Clone()
			req.Header.Set("Cookie", "persona_web_shell=other-ui/other-shell")

			if !webShellRequestSecure(req) {
				t.Fatalf("webShellRequestSecure() = false, want true for chained browser-HTTPS proxy headers %v", tc.header)
			}
			if ext, id, ok := readWebShellCookie(req); ok {
				t.Fatalf("readWebShellCookie() accepted unprefixed cookie over browser-HTTPS chain: got (%q, %q)", ext, id)
			}

			req.Header.Set("Cookie", "persona_web_shell=other-ui/other-shell; __Host-persona_web_shell=focus-ui/focus-4layer")
			if ext, id, ok := readWebShellCookie(req); !ok || ext != "focus-ui" || id != "focus-4layer" {
				t.Fatalf("readWebShellCookie() with __Host- cookie = (%q, %q, %v), want (focus-ui, focus-4layer, true)", ext, id, ok)
			}
		})
	}
}
