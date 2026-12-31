package previeworigin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbeSandboxOriginHealthAndCSP(t *testing.T) {
	// 1. Healthy sandbox server with strict CSP passes.
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; frame-ancestors https://persona.example.com")
		w.WriteHeader(http.StatusOK)
	}))
	defer good.Close()

	cfg := &SiteConfig{PublicURL: "https://persona.example.com", SandboxOrigin: good.URL}
	if err := ProbeSandboxOrigin(context.Background(), cfg, good.Client()); err != nil {
		t.Fatalf("ProbeSandboxOrigin good server failed: %v", err)
	}

	// 2. Missing CSP header fails.
	noCSP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer noCSP.Close()
	if err := ProbeSandboxOrigin(context.Background(), &SiteConfig{PublicURL: "https://persona.example.com", SandboxOrigin: noCSP.URL}, noCSP.Client()); err == nil {
		t.Fatal("expected missing CSP header to fail probe")
	}

	// 3. Wildcard frame-ancestors * fails.
	wild := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors *")
		w.WriteHeader(http.StatusOK)
	}))
	defer wild.Close()
	if err := ProbeSandboxOrigin(context.Background(), &SiteConfig{PublicURL: "https://persona.example.com", SandboxOrigin: wild.URL}, wild.Client()); err == nil {
		t.Fatal("expected frame-ancestors * to fail probe")
	}
}
