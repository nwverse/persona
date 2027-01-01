package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var readonlyRoles = map[string]assistantwire.ModelTier{
	"dev":       {Launcher: "claude", DisplayName: "Developer"},
	"claude-ro": {Launcher: "claude", DisplayName: "Claude reviewer", Readonly: true},
	"codex-ro":  {Launcher: "codex", DisplayName: "Codex reviewer", Readonly: true},
}

func newReadonlyModeEnv(t *testing.T) *rolePermEnv {
	t.Helper()
	env := newRolePermEnv(t, dispatchcap.TierFullAccess, readonlyRoles, nil)
	env.hub.mu.Lock()
	env.hub.codexLauncher = true
	env.hub.mu.Unlock()
	return env
}

func (e *rolePermEnv) setting(t *testing.T, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	e.svc.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("set %s: %d %s", body, w.Code, w.Body)
	}
}

func pipelineTask(stages ...map[string]any) map[string]any {
	return map[string]any{
		"title": "Reviewed work", "readonly": false, "role": "worker", "machine": "box", "cwd": "/code/app",
		"workspace": "none", "why": "box has the repo", "user_requested": true, "prompt": "Investigate, implement, and review.",
		"done_when":     []string{"Fixed and reviewed"},
		"role_pipeline": map[string]any{"enabled": true, "stages": stages},
	}
}

func (e *rolePermEnv) planPipeline(t *testing.T, stages ...map[string]any) string {
	t.Helper()
	return e.plan(t, "conv1", pipelineTask(stages...))
}

func (e *rolePermEnv) startPipeline(t *testing.T, stages ...map[string]any) {
	t.Helper()
	e.start(e.planPipeline(t, stages...))
}

// waitStage returns the start parameters of the n-th Agent (from 1) once the task links it.
func (e *rolePermEnv) waitStage(t *testing.T, n int) map[string]any {
	t.Helper()
	e.hub.waitStarts(t, n)
	waitLinkedSession(t, e.svc, e.hub, "rp-sess-"+string(rune('0'+n)))
	return e.hub.startAt(n - 1)
}

func TestReadonlyStagesUsePromptConstraintsWithoutHardEnforcement(t *testing.T) {
	for _, tc := range []struct {
		role, wantMode string
	}{
		{"claude-ro", proto.ModeBypass},
		{"codex-ro", proto.ModeDefault},
	} {
		t.Run(tc.role, func(t *testing.T) {
			env := newReadonlyModeEnv(t)
			planID := env.planPipeline(t,
				map[string]any{"role": "@" + tc.role, "prompt": "Investigate carefully."},
				map[string]any{"role": "@dev", "prompt": "Implement the fix."},
			)
			env.start(planID)
			env.hub.waitStarts(t, 1)
			s0 := env.hub.startAt(0)
			if s0["enforce_readonly"] != nil {
				t.Fatalf("stage 0 sent enforce_readonly: %+v", s0)
			}
			if tc.role == "claude-ro" && s0["permission_mode"] != proto.ModeBypass {
				t.Fatalf("stage 0 permission_mode = %v, want bypassPermissions", s0["permission_mode"])
			}
			prompt, _ := s0["prompt"].(string)
			if !strings.Contains(prompt, "read-only") && !strings.Contains(prompt, "Read only") {
				t.Fatalf("stage 0 prompt missing read-only instruction: %q", prompt)
			}
			_ = json.Valid
		})
	}
}
