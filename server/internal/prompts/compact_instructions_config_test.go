package prompts

import (
	"strings"
	"testing"
)

func TestConfiguredCompactInstructionsModes(t *testing.T) {
	const custom = "CUSTOM_COMPACT_RULES: preserve live switches."
	for _, mode := range []string{"", CompactModeDefault, CompactModeNone, "unknown"} {
		if got := RenderConfiguredCompactInstructions(CompactInstructionsConfig{Mode: mode, Custom: custom}); got != "" {
			t.Fatalf("mode %q must return empty instruction, got %q", mode, got)
		}
	}
	if got := RenderConfiguredCompactInstructions(CompactInstructionsConfig{Mode: CompactModeCustom, Custom: custom}); got != custom {
		t.Fatalf("custom mode must return the owner text verbatim, got %q", got)
	}
	if got := RenderConfiguredCompactInstructions(CompactInstructionsConfig{Mode: CompactModeCustom}); got != "" {
		t.Fatalf("empty custom text must return empty instruction, got %q", got)
	}
}

func TestAutomaticCompactionPreferences(t *testing.T) {
	for _, mode := range []string{"", CompactModeDefault, CompactModeCustom, CompactModeNone} {
		cfg := AutoCompact{CompactMode: mode, CompactCustom: "Custom checkpoint"}
		d := AssistantClaudeMD{Language: "English", CompactMode: mode, CompactCustom: cfg.CompactCustom}
		standard := RenderAssistantClaudeMD(d)
		d.Direct = true
		for _, s := range []string{
			standard,
			RenderAssistantClaudeMD(d),
			RenderAssistantSpaceClaudeMD(AssistantSpaceClaudeMD{AutoCompact: cfg}),
			RenderAssistantHealthClaudeMD(AssistantHealthClaudeMD{AutoCompact: cfg}),
		} {
			if strings.Contains(s, "Custom checkpoint") != (mode == CompactModeCustom) {
				t.Fatalf("custom text presence mismatch for %q:\n%s", mode, s)
			}
			for _, forbidden := range []string{"Compact UTF-8", "4096", "10240", "six sections"} {
				if strings.Contains(s, forbidden) {
					t.Fatalf("generated instruction file for %q still contains built-in compaction text %q:\n%s", mode, forbidden, s)
				}
			}
		}
	}
}
