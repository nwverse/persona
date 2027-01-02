package hub

import (
	"strings"
	"testing"
)

func TestTokenDepsDefaultNameLinkEntryMissingDoesNotPanic(t *testing.T) {
	h := &Hub{
		cfg: &Config{},
	}
	h.reg().SetStarted(true)
	h.reg().SetConfigEntries([]MachineConfig{
		{ID: "mac-1", Name: "Studio", Kind: kindLink},
	})
	deps := h.tokenDeps()

	if got := deps.DefaultName("link", "mac-1"); !strings.Contains(got, "Studio") || !strings.Contains(got, "Persona Link") {
		t.Fatalf("DefaultName(link, present) = %q, want Studio + Persona Link", got)
	}

	// Simulate concurrent machine removal between LinkEntry and DefaultName during POST /api/v1/auth/tokens.

	h.reg().SetConfigEntries(nil)

	wantFallback := deps.DefaultName("other", "")
	if got := deps.DefaultName("link", "mac-1"); got != wantFallback {
		t.Fatalf("DefaultName(link, removed) = %q, want fallback %q", got, wantFallback)
	}
}
