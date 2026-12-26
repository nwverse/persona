//go:build !assistant_shard || assistant_models

package assistant

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
)

// The switches the call sites read follow usage: none for general information, all for anything else; so the health
// space (its default category health) keeps every switch on, the main space none, and an unknown track every one.
func TestPolicyOf(t *testing.T) {
	if got := policyOf(infoUse{Known: true}); got != (TrackPolicy{}) {
		t.Errorf("general = %+v", got)
	}
	if got := policyOf(infoUse{}); got != strictPolicy {
		t.Errorf("unknown = %+v, want strict", got)
	}
	sensitivePol := TrackPolicy{Redact: true, HideFromExtensions: true, ConfirmOutbound: true, DenyMainRead: true}
	for _, info := range []infoUse{{Categories: []string{categoryHealth}, Known: true}, {Categories: []string{categoryLegalID}, Known: true}} {
		if got := policyOf(info); got != sensitivePol {
			t.Errorf("%s = %+v, want %+v", fmt.Sprint(info.Categories), got, sensitivePol)
		}
	}
}

// Every row of the health space's outbound table (docs/assistant/health.md "Outbound") is a scene whose rule for the
// health space's information is what the row says: the health space behaves as before.
func TestUsageHealthOutbound(t *testing.T) {
	health := infoUse{Categories: []string{categoryHealth}, Known: true, SourceTrack: SpaceHealth,
		Rules: builtinKindConfigs()[trackKindHealth].Usage}
	for _, row := range []struct {
		exit string
		sc   scene
		want usageRule
	}{
		{"push: turn ended, notify_user, plan waiting, scheduled task failed", sceneLockScreen, usageRedact},
		{"phone local notification: phone_notify", sceneLockScreen, usageRedact},
		{"push for question and authorization cards", sceneLockScreen, usageRedact},
		{"Lark bot and plugin channels: forwarded notices, all cards, all questions", sceneLockScreen, usageRedact},
		{"agent_send, agent_start", sceneHandOff, usageConfirm},
		{"task_plan", sceneHandOff, usageConfirm},
		{"mail_send and connector writes", sceneOthers, usageConfirm},
		{"Lark writes", sceneOthers, usageConfirm},
		{"kb_update, kb_history_*", sceneKBWrite, usageDeny},
		{"third-party extensions", sceneExtension, usageDeny},
		{"the main chat's Read and Edit of its directory", sceneElsewhere, usageMinimal},
		{"memory and conversations within the space", sceneSourceTrack, usageAllow},
	} {
		if got := usage(health, row.sc, extensionGrant{}); got != row.want {
			t.Errorf("%s: %d, want %d", row.exit, got, row.want)
		}
	}
}
