//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The direct prompt profile for direction leaders (docs/assistant/assistant.md "Prompt profiles"). A leader's system prompt is its complete role policy followed by its direction's notes in every case,
// never a pointer or a file. Under the direct profile its per-turn context is the direct one and keeps its role line, the
// direction's name and project status and the owner's rulebooks and decisions; with prompt_direct stored false it is
// the standard leader context (TestStandardPromptProfileParity pins those bytes, and guided's).
func TestDirectLeaderProfile(t *testing.T) {
	for _, direct := range []bool{true, false} {
		s, _ := notesEnv(t)
		ctx := context.Background()
		setSettings(t, s, func(v *Settings) {
			v.Main, v.MachineID, v.OrchestrationPolicy = "conv1", "server", orchestrationAutonomous
			if !direct {
				standardUnderAutonomous(v)
			}
		})
		if _, _, err := s.setDirectionNotes(ctx, "conv_lead", "Readings: the store build number.\n- Never deploy on Fridays.", nil); err != nil {
			t.Fatal(err)
		}
		parts := s.settings(ctx).supervisionParts(supervisionrole.RoleLeader())
		full := prompts.RenderSupervisionReference(parts)
		notes := prompts.RenderDirectionNotes(s.directionPrompt(ctx, "conv_lead"))
		if got := dispatchedPolicy(t, s, "conv_lead"); parts.Direct || got != full+"\n\n"+notes || !strings.Contains(got, "Never deploy on Fridays.") ||
			strings.Contains(got, prompts.SupervisionReferenceFile) || mustSupervisionInstructions(t, s, ctx, "server", "conv_other") != full {
			t.Fatalf("direct=%v: a leader's policy is not its complete role policy and notes:\n%s", direct, got)
		}
		for _, id := range []string{"conv_lead", "conv_other"} {
			text := s.Context(ctx, ContextParams{MachineID: "server", SessionID: id}).Text
			if !strings.HasPrefix(text, "**这是 leader 对话**（主管，方向「") || strings.Contains(text, "需要时用工具查") != direct ||
				direct && strings.Contains(text, "Autonomous tier active") {
				t.Fatalf("direct=%v %s: not the leader's context:\n%s", direct, id, text)
			}
			if id == "conv_lead" && (!strings.Contains(text, "「Weather」") || !strings.Contains(text, "天气 App 的 iOS 和安卓版")) {
				t.Fatalf("direct=%v: leader context lost the direction or its project status:\n%s", direct, text)
			}
			want := map[bool]string{true: "direct leader", false: "standard leader"}[direct]
			if logged, _ := s.live.profiles.Load(id); logged != want {
				t.Fatalf("direct=%v %s: the logged prompt profile is %v", direct, id, logged)
			}
			if direct {
				for _, kept := range []string{s.leaderRulebooksSection(ctx, "server", id), s.leaderDecisionsSection(ctx, "server", id)} {
					if !strings.Contains(text, kept) {
						t.Fatalf("direct %s context lost the owner's rules or decisions %q", id, kept)
					}
				}
			}
		}
	}
}
