//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCodexReadonlyRoutineToolPolicy(t *testing.T) {
	for _, tc := range []struct {
		mode, role, routine string
		want                bool
	}{
		{"readonly", "routine", "job", true},
		{"plan", "routine", "job", true},
		{"read-only", "routine", "job", true},
		{"readonly", "routine", "", false},
		{"readonly", "", "job", false},
		{"workspace", "routine", "job", false},
		{"full", "routine", "job", false},
	} {
		for _, method := range []string{"thread/start", "thread/resume"} {
			t.Run(strings.Join([]string{method, tc.mode, tc.role, tc.routine}, "/"), func(t *testing.T) {
				n := codexTestNode(t)
				withFakeHub(t, n)
				n.noteModes(testThread, tc.mode, "")
				p, c, f := newFakeCodex(t, n, t.TempDir())
				p.id = testThread
				p.model.Strict = true
				p.model.Source.Role, p.model.Source.Routine = tc.role, tc.routine
				p.codexRoutine = codexRoutineScope(tc.mode, p.model)
				f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				if err := c.start(context.Background(), testThread, p.cwd, method == "thread/resume"); err != nil {
					t.Fatal(err)
				}
				var req struct {
					Config                  map[string]any
					ApprovalPolicy, Sandbox string
				}
				if err := json.Unmarshal(f.sent(method)[0].Params, &req); err != nil {
					t.Fatal(err)
				}
				env := req.Config["mcp_servers.persona.env"].(map[string]any)
				if (env[assistantwire.CodexReadonlyRoutineEnv] == "1") != tc.want || env["PERSONA_SESSION_ID"] != c.key {
					t.Fatal("unexpected routine scope or session binding")
				}
				want, got := map[string]any{}, map[string]any{}
				if tc.want {
					if req.ApprovalPolicy != "never" || req.Sandbox != "read-only" {
						t.Fatal("read-only thread policy changed")
					}
					for _, name := range []string{"persona_tools_search", "kb_get", "kb_list", "kb_search", "kb_update", "inbox_post", "schedule_run_quiet", "schedule_state_set"} {
						want["mcp_servers.persona.tools."+name+".approval_mode"] = "approve"
					}
				}
				for key, value := range req.Config {
					if strings.HasSuffix(key, "approval_mode") {
						got[key] = value
					}
				}
				if !reflect.DeepEqual(want, got) {
					t.Fatalf("tool approval overrides = %v, want %v", got, want)
				}
			})
		}
	}
}

func TestCodexReadonlyRoutineRequiresFreshServerOnModeChange(t *testing.T) {
	for _, modes := range [][2]string{{"workspace", "readonly"}, {"readonly", "workspace"}, {"plan", "full"}} {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, c, f := newFakeCodex(t, n, t.TempDir())
		p.id = testThread
		p.model.Strict = true
		p.model.Source.Role, p.model.Source.Routine = "routine", "job"
		p.codexRoutine = codexRoutineScope(modes[0], p.model)
		if p.needsRestartFor(modes[0]) || !p.needsRestartFor(modes[1]) {
			t.Fatalf("incorrect restart decision for %v", modes)
		}
		n.noteModes(testThread, modes[1], "")
		c.mu.Lock()
		c.threadID, c.turnID = testThread, "busy"
		c.mu.Unlock()
		if err := c.deliver(context.Background(), "", "next", nil); !errors.Is(err, errAssistantOriginBusy) || len(f.sent("turn/start"))+len(f.sent("turn/steer")) != 0 {
			t.Fatalf("delivered to stale server for %v: %v", modes, err)
		}
	}
}

func TestCodexRoutineScopeDoesNotFollowAttribution(t *testing.T) {
	var execution modelExecution
	execution.Source.Role, execution.Source.Routine = "routine", "job"
	if scope := codexRoutineScope("readonly", execution); scope != "" {
		t.Fatalf("manual input inherited %q", scope)
	}
	execution.Strict = true
	if scope := codexRoutineScope("readonly", execution); scope != "job" {
		t.Fatalf("missing scheduled scope: %q", scope)
	}
	execution.Strict = false
	if scope := codexRoutineScope("readonly", execution); scope != "" {
		t.Fatalf("manual follow-up inherited %q", scope)
	}
}
