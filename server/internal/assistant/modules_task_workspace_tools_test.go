package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/proto"
)

var taskWorkspaceTools = []string{
	"workspace_directions", "workspace_repositories", "workspace_profiles", "workspace_attention_prefs",
}

func TestTaskWorkspaceConfigToolsStayDeferred(t *testing.T) {
	st := &memStore{}
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	check := func(e *todoEnv, enabled, deferred bool) []string {
		t.Helper()
		devices := newFleetDevs()
		devices.add("macbook", "Mac")
		e.s.devs = devices
		e.f.mu.Lock()
		e.f.hello.Assistant.MachineID = "macbook"
		e.f.mu.Unlock()
		out, handled, err := e.s.NodeRequest(t.Context(), "macbook", "mcp.tools", json.RawMessage(`{"assistant":true,"session_id":"owner"}`))
		if err != nil || !handled {
			t.Fatalf("mcp.tools: handled %v, error %v", handled, err)
		}
		tools, ok := out.(map[string]any)["tools"].([]proto.Tool)
		if !ok || len(tools) == 0 {
			t.Fatal("assistant discovery list is empty")
		}
		var found, resident []string
		for _, tool := range tools {
			if slices.Contains(taskWorkspaceTools, tool.Name) {
				found = append(found, tool.Name)
				if tool.DeferLoading != deferred {
					t.Errorf("%s deferred = %v, want %v", tool.Name, tool.DeferLoading, deferred)
				}
			}
			if !tool.DeferLoading {
				resident = append(resident, tool.Name)
			}
		}
		want := taskWorkspaceTools
		if !enabled {
			want = nil
		}
		if !slices.Equal(found, want) {
			t.Errorf("configuration tools = %v, want %v", found, want)
		}
		return resident
	}
	off := taskWorkspaceEnv(t, st)
	baseline := check(off, false, true)
	for _, name := range taskWorkspaceTools {
		if _, err := off.s.runTool(t.Context(), "macbook", "owner", name, nil); err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Errorf("module-off %s: %v", name, err)
		}
	}
	if !taskWorkspaceCompiled() {
		return
	}
	enableTaskWorkspaceConfig(t, st)
	if resident := check(taskWorkspaceEnv(t, st), true, true); !slices.Equal(resident, baseline) {
		t.Fatalf("enabling the module changed the resident inventory: %v -> %v", baseline, resident)
	}
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true, "load_all_tools": true}); err != nil {
		t.Fatal(err)
	}
	check(taskWorkspaceEnv(t, st), true, false)
}

func TestTaskWorkspaceConfigToolWritesAwaitTheOwnerPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("task-workspace is excluded from this build")
	}
	st := repositorystore.New(todoTestDB(t))
	enableTaskWorkspaceConfig(t, st)
	if err := st.PutSetting(t.Context(), directionsKey, map[string]*direction{
		"dir_release": {Name: "Release", At: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	e := taskWorkspaceEnv(t, st)
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "c1"
		v.Leaders = []string{"dir_release"}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	call := func(name, args string) proto.ToolResult { return repositoryAddCall(ctx, e.s, name, args) }
	approve := func(name, args string, allow bool, before func()) proto.ToolResult {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() { done <- call(name, args) }()
		card, ok := awaitCard(e.s)
		if !ok || card.ToolName != name || card.Kind != proto.IxPermission || card.SessionID != "c1" {
			t.Fatalf("%s opened unexpected confirmation: %+v", name, card)
		}
		before()
		answerCard(t, e.s, card.ID, proto.Resolution{Allow: &allow})
		select {
		case out := <-done:
			return out
		case <-ctx.Done():
			t.Fatalf("%s still waiting after owner answer: %v", name, ctx.Err())
			return proto.ToolResult{}
		}
	}
	if out := call("workspace_attention_prefs", `{"digest_window_minutes":60,"manager":"other"}`); !out.IsError || len(e.s.pendingQuestions()) != 0 {
		t.Fatalf("tool accepted a model-chosen manager: %+v", out)
	}
	out := approve("workspace_attention_prefs", `{"digest_window_minutes":60}`, true, func() {
		if got := e.s.settings(ctx).todosV2DigestWindowMinutes(); got != 0 {
			t.Fatalf("digest already changed before approval: %d", got)
		}
	})
	if out.IsError || !strings.Contains(out.Content[0].Text, `"digest_window_minutes":60`) {
		t.Fatalf("digest change: %+v", out)
	}
	if w := e.must("GET", taskWorkspacePrefix+"/attention-prefs?manager=assistant", ""); !strings.Contains(w.Body.String(), `"digest_window_minutes":60`) {
		t.Fatalf("MCP change missing from HTTP: %s", w.Body)
	}

	const profileEdit = `{"edit":{"workspace_rules":{"branch_template":"review/{task-id}"},"task_workspace_preference":"prefer-new"}}`
	for _, allowed := range []bool{false, true} {
		out := approve("workspace_profiles", profileEdit, allowed, func() {
			if cfg := e.s.settings(ctx); cfg.WorkspaceRules.BranchTemplate != "" || workspacePreferenceOf(cfg) != preferExisting {
				t.Fatalf("profile changed before approval: %+v", cfg.WorkspaceRules)
			}
		})
		want := ""
		if allowed {
			want = "review/{task-id}"
		}
		if got := e.s.settings(ctx).WorkspaceRules.BranchTemplate; out.IsError || got != want {
			t.Fatalf("profile after allow=%v: got %q, want %q (%+v)", allowed, got, want, out)
		}
	}

	const repo = `{"add":{"url":"https://code.example.test/team/project","save_mode":"reference"}}`
	out = approve("workspace_repositories", repo, true, func() {
		doc, err := e.s.repositoryDocument(ctx)
		if err != nil || len(doc.Repositories) != 0 {
			t.Fatalf("repository already saved before approval: %+v, %v", doc, err)
		}
	})
	if w := e.must("GET", taskWorkspacePrefix+"/repositories?manager=assistant", ""); out.IsError ||
		!strings.Contains(w.Body.String(), `"canonical_url":"https://code.example.test/team/project"`) {
		t.Fatalf("MCP repository missing from the catalog: %+v, %s", out, w.Body)
	}

	const notes = `{"id":"dir_release","notes":"Review the evidence."}`
	other := e.s.Tool(ctx, ToolCall{Name: "workspace_directions", MachineID: "server", SessionID: "another", Arguments: json.RawMessage(notes)})
	if !other.IsError || len(e.s.pendingQuestions()) != 0 {
		t.Fatalf("a side conversation could propose direction notes: %+v", other)
	}
	out = approve("workspace_directions", notes, true, func() {
		if got := e.s.directionOf("dir_release"); got == nil || got.Notes != "" {
			t.Fatalf("direction notes changed before approval: %+v", got)
		}
	})
	if w := e.must("GET", taskWorkspacePrefix+"/directions/dir_release?manager=assistant", ""); out.IsError ||
		!strings.Contains(w.Body.String(), `"notes":"Review the evidence."`) {
		t.Fatalf("MCP direction notes missing from HTTP: %+v, %s", out, w.Body)
	}
}
