package prompts

import (
	"strings"
	"testing"
	"time"
)

func TestSnapshotQuotaGuardrailRenderingOmitsFinePercentages(t *testing.T) {
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	quota := &SnapshotQuota{Guardrails: []SnapshotQuotaGuardrail{
		{Provider: "example", Level: "pause_background", Warning: true},
	}}
	text := RenderSnapshot(Snapshot{Now: now, Zone: "UTC", Quota: quota})
	if !strings.Contains(text, "example guardrail pause_background (warning)") {
		t.Fatalf("rendered snapshot lacks the coarse guardrail: %q", text)
	}
	if strings.Contains(text, "observed_percent") || strings.Contains(text, "70.1") {
		t.Fatalf("fine guardrail data leaked into the prompt: %q", text)
	}
}
