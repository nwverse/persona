package textlookup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOversizedBodyReturnsTooLargeCode(t *testing.T) {
	called := false
	svc := New(
		func() (Provider, bool) {
			return NewProvider("dict", "en", "Dict", func(context.Context, string, any, any) error {
				called = true
				return nil
			}), true
		},
		nil,
		nil,
		nil,
	)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	oversized := `{"word":"context","context":"` + strings.Repeat("a", 8<<10) + `"}`
	if len(oversized) <= 8<<10 {
		t.Fatalf("test payload length = %d, want > %d", len(oversized), 8<<10)
	}

	for _, path := range []string{"/api/v1/text-lookup/lookup", "/api/v1/text-lookup/words"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(oversized))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("POST %s status = %d, want %d (body: %s)", path, rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
			}
			var resp struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response JSON: %v (raw: %s)", err, rec.Body.String())
			}
			if resp.Code != proto.CodeTooLarge {
				t.Fatalf("POST %s code = %q, want %q (body: %s)", path, resp.Code, proto.CodeTooLarge, rec.Body.String())
			}
			if resp.Error == "" {
				t.Fatalf("POST %s expected non-empty error message (body: %s)", path, rec.Body.String())
			}
		})
	}
	if called {
		t.Fatal("oversized request should be rejected before calling provider")
	}
}
