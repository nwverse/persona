//go:build !windows

package herdr

import (
	"strings"
	"testing"
)

func TestHerdrServerUnitOfSession(t *testing.T) {
	if got := unitOf(""); got != unit {
		t.Fatalf("default unit = %q, want %q", got, unit)
	}
	for _, session := range []string{"custom-data-directory", "custom/path with.dots"} {
		if got := unitOf(session); got == unit || strings.ContainsAny(got, "./ ") {
			t.Fatalf("unit %q for session %q", got, session)
		}
	}
}
