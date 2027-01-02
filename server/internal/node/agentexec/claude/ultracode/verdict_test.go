package ultracode

import (
	"strings"
	"testing"
)

func TestUltracodeVersionGate(t *testing.T) {
	for _, tc := range []struct {
		version   string
		supported bool
	}{
		{"", true}, {"unknown", true}, {"2.1.202", false}, {"2.1.203", false}, {"2.1.283", false},
		{"2.1.284", true}, {"2.1.318", true}, {"v2.1.318", true}, {"2.2.0", true}, {"3.0.0", true},
		{"2.1.284-beta.1", true}, {"2.1.284+build", true}, {"1.9.999", false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			if got := versionNote(tc.version) == ""; got != tc.supported {
				t.Fatalf("supported=%v, want %v", got, tc.supported)
			}
		})
	}
}

func TestUltracodeOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		on           bool
		value        *bool
		note         string
		rejected     bool
	}{
		{"on", "Ultracode on (this session only): dynamic workflows on every task. Effort stays high.", true, new(true), "", false},
		{"off", "Ultracode off. Effort stays max.", false, new(false), "", false},
		{"workflows", "Ultracode needs dynamic workflows enabled (see /config).", true, nil, "工作流", false},
		{"model", "Ultracode isn't available on Sonnet. Switch to Opus to use it.", true, nil, "Sonnet", true},
		{"invalid", "Invalid argument: ultracode on", true, nil, "未接受", false},
		{"usage", "Usage: /effort [auto|low|medium|high|xhigh|max] or /effort ultracode [on|off]", true, nil, "未接受", false},
		{"env", "Not applied: CLAUDE_CODE_EFFORT_LEVEL=high overrides effort this session, and max is session-only (nothing saved)", true, nil, "CLAUDE_CODE_EFFORT_LEVEL=high", false},
		{"env override", "CLAUDE_CODE_EFFORT_LEVEL=high overrides this session — clear it and max takes over", true, nil, "CLAUDE_CODE_EFFORT_LEVEL=high", false},
		{"opposite", "Ultracode off. Effort stays high.", true, new(false), "", false},
		{"unknown", "Working…", true, nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, note, rejected := outcome("❯ "+command(tc.on)+"\n  ⎿ "+tc.output, tc.on)
			if (got == nil) != (tc.value == nil) || got != nil && *got != *tc.value || !strings.Contains(note, tc.note) || tc.note == "" && note != "" || rejected != tc.rejected {
				t.Fatalf("got %v %q %v", got, note, rejected)
			}
		})
	}
	for _, shown := range []string{"Ultracode on (this session only): dynamic workflows on every task. Effort stays high.", "❯ /effort ultracode on\nUltracode on (this session only): dynamic workflows on every task. Effort stays high.\n❯ /effort ultracode on"} {
		if got, note, _ := outcome(shown, true); got != nil || note != "" {
			t.Fatalf("accepted stale verdict: %v %q", got, note)
		}
	}
}

// These screens are synthetic, using the issue's verdicts and the installed
// CLI's static strings. No real Claude session or personal transcript is used.
func TestUltracodeScreenFixtures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		on    bool
		value *bool
		note  string
	}{
		{"on", true, new(true), ""}, {"off", false, new(false), ""},
		{"workflows", true, nil, "工作流"}, {"model", true, nil, "Sonnet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, note, _ := outcome(screenFixture(t, "claude-2.1.318-ultracode-"+tc.name+".txt"), tc.on)
			if (value == nil) != (tc.value == nil) || value != nil && *value != *tc.value || !strings.Contains(note, tc.note) {
				t.Fatalf("value=%v note=%q", value, note)
			}
		})
	}
}
