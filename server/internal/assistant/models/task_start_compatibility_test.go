package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTaskStartCompatibility(t *testing.T) {
	t.Run("empty execution fields keep the existing launcher selection", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t)
		h.settings.collaborationRoles = false
		req := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"}}
		want, wantErr := c.TaskStartLauncher(t.Context(), req, "box")
		got, err := c.TaskStartCompatibility(t.Context(), req, "box")
		if err != nil || wantErr != nil || got != want {
			t.Fatalf("compatibility = %q, %v; selection = %q, %v", got, err, want, wantErr)
		}
	})

	t.Run("a blocked launcher is returned for the caller health check", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t)
		h.settings.collaborationRoles = false
		c.health.Recs = map[string]*LauncherHealth{
			HealthKey("box", "codex"): {
				Machine: "box", Launcher: "codex", State: HealthFailing, Kind: ErrKindUsageLimit,
				Error: "usage limit reached", CheckedAt: time.Now(),
			},
		}
		req := LaunchResolveReq{EntryPoint: "task_plan", Draft: assistantwire.LaunchDraftInput{
			Machine: "box", Workdir: "/code/app", Runtime: "codex",
		}}
		got, err := c.TaskStartCompatibility(t.Context(), req, "box")
		if err != nil || got != "codex" {
			t.Fatalf("compatibility = %q, %v; want codex with no resolution error", got, err)
		}
	})
}
