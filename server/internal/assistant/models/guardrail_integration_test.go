package models

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/devices"
)

func softBackgroundGuardrailPool() string {
	return `{"id":"example-pool","provider":"example","pool_kind":"metered","launchers":["claude"],
		"guardrail":{"mode":"soft_tiered","level":"pause_background","paused_workloads":["background_routine"],"incomplete":true}}`
}

func TestTaskGuardrailBlockIsSourceBoundAndWorkloadAware(t *testing.T) {
	doc := quotaDoc("claude", "claude", softBackgroundGuardrailPool())
	s, _, _ := quotaRoutingService(t, doc)

	background := WithGuardrailWorkload(context.Background(), quotaroute.WorkloadBackgroundRoutine)
	block := s.TaskGuardrailBlock(background, "server", "claude", "")
	if block == nil || !block.GuardrailBlocked() || !block.QuotaBlocked || block.GuardrailRetryAt().IsZero() {
		t.Fatalf("background block = %+v, want a bounded guardrail refusal", block)
	}
	if block.QuotaNote == "" {
		t.Fatal("the guardrail refusal needs readable text")
	}
	if got := s.TaskGuardrailBlock(context.Background(), "server", "claude", ""); got != nil {
		t.Fatalf("interactive main was soft-blocked: %+v", got)
	}
	if got := s.TaskGuardrailBlock(background, "server", "codex", ""); got != nil {
		t.Fatalf("a launcher outside the bound pool was affected: %+v", got)
	}
}

func TestGuardrailSelectionAppliesInEveryModeAndOrderedPolicy(t *testing.T) {
	doc := quotaDoc("claude", "claude", softBackgroundGuardrailPool())
	for _, mode := range []string{quotaroute.ModeOff, quotaroute.ModeShadow, quotaroute.ModeOn} {
		for _, tier := range []string{"pace", "ordered"} {
			t.Run(mode+"/"+tier, func(t *testing.T) {
				s, _, _ := quotaRoutingService(t, doc)
				setQuotaRoutingMode(s, mode)
				ctx := WithGuardrailWorkload(context.Background(), quotaroute.WorkloadBackgroundRoutine)
				pick, err := s.PickTierCandidate(ctx, tier, TierFacts{Machine: "server"})
				if err != nil {
					t.Fatal(err)
				}
				if len(pick.Checks) == 0 || pick.Checks[0].Launcher != "claude" {
					t.Fatalf("checks = %+v, want the restricted first candidate", pick.Checks)
				}
				if pick.Checks[0].Available || pick.Checks[0].guardrailLevel != quotaroute.GuardrailLevelPauseBackground {
					t.Fatalf("restricted candidate was not marked by its guardrail: %+v", pick.Checks[0])
				}
				if pick.Candidate == 0 && pick.GuardrailBlocked() {
					t.Fatal("a restricted candidate stayed selected although another candidate exists")
				}
			})
		}
	}
}

func TestGuardrailStaleDocumentFailsOpen(t *testing.T) {
	readAt := time.Now().Add(-24 * time.Hour)
	raw := json.RawMessage(`{"schema":"quota/1","pools":[` + softBackgroundGuardrailPool() + `]}`)
	old := devices.NewUsageQuotaDocument("claude", "claude", raw, readAt, false)
	s, _, _ := quotaRoutingService(t, old)
	background := WithGuardrailWorkload(context.Background(), quotaroute.WorkloadBackgroundRoutine)
	if got := s.TaskGuardrailBlock(background, "server", "claude", ""); got != nil {
		t.Fatalf("stale guardrail blocked work: %+v", got)
	}
}
