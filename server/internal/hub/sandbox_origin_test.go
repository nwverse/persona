package hub

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

func TestSandboxOriginZeroConfigDefaultAndCrossOriginValidation(t *testing.T) {
	// Zero-config single-domain default: empty sandbox_origin passes and does NOT advertise previeworigin.FeatureSandboxOrigin.
	h := &Hub{version: "test", cfg: &Config{Name: "home", PublicURL: "https://persona.example.com"}}
	if err := h.cfg.originSite().CheckSandboxOrigin(); err != nil {
		t.Fatalf("empty sandbox_origin failed: %v", err)
	}
	if slices.Contains(h.features(), previeworigin.FeatureSandboxOrigin) || h.hello().SandboxOrigin != "" {
		t.Fatalf("zero-config hub unexpectedly advertised sandbox_origin: features=%v hello=%q",
			h.features(), h.hello().SandboxOrigin)
	}

	// Valid distinct HTTPS cross-origin sandbox_origin advertises previeworigin.FeatureSandboxOrigin and hello.sandbox_origin.
	h2 := &Hub{
		version: "test",
		cfg: &Config{
			Name:          "home",
			PublicURL:     "https://persona.example.com",
			SandboxOrigin: "https://sandbox.example.net",
		},
	}
	if err := h2.cfg.originSite().CheckSandboxOrigin(); err != nil {
		t.Fatalf("valid sandbox_origin failed: %v", err)
	}
	if !slices.Contains(h2.features(), previeworigin.FeatureSandboxOrigin) {
		t.Fatalf("expected %q in features: %v", previeworigin.FeatureSandboxOrigin, h2.features())
	}
	if got := h2.hello().SandboxOrigin; got != "https://sandbox.example.net" {
		t.Fatalf("hello.sandbox_origin = %q, want %q", got, "https://sandbox.example.net")
	}

	// Extensions cannot spoof sandbox_origin feature via extReport.
	h3 := newTestHub(t)
	h3.keepExtReport("extension", &extwire.Report{Features: []string{previeworigin.FeatureSandboxOrigin}})
	if slices.Contains(h3.features(), previeworigin.FeatureSandboxOrigin) {
		t.Fatalf("extension report spoofed %q", previeworigin.FeatureSandboxOrigin)
	}
}
