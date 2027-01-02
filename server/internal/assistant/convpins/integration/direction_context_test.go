package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type dirContextStore struct{ *memTodoStore }

func (dirContextStore) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return nil, nil
}

type dirContextHub struct {
	*kbHelloNode
	pmu     sync.Mutex
	prompts []string
}

func (h *dirContextHub) AppCall(ctx context.Context, p w.AppCall) (json.RawMessage, error) {
	if p.AppID == w.AppPlugins && p.Method == w.PluginsDirectionContext {
		var in w.DirectionContextParams
		_ = json.Unmarshal(p.Params, &in)
		var blocks []w.ExtensionContextBlock
		for _, id := range in.Directions {
			switch id {
			case "dir-alpha":
				blocks = append(blocks, w.ExtensionContextBlock{Extension: "dir-ext", Name: "DirExt", Direction: id, Text: "- Alpha workspace: /ws/alpha-only"})
			case "dir-beta":
				blocks = append(blocks, w.ExtensionContextBlock{Extension: "dir-ext", Name: "DirExt", Direction: id, Text: "- Beta workspace: /ws/beta-only"})
			case "dir-solo":
				blocks = append(blocks, w.ExtensionContextBlock{Extension: "dir-ext", Name: "DirExt", Direction: id, Text: "- Solo workspace: /ws/solo-only"})
			}
		}
		return json.Marshal(w.ExtensionContextResult{Blocks: blocks})
	}
	return h.kbHelloNode.AppCall(ctx, p)
}

func (h *dirContextHub) DeviceCall(ctx context.Context, p w.DeviceCall) (json.RawMessage, error) {
	if p.Method == w.DeviceSessionStart {
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		h.pmu.Lock()
		if s, _ := params["prompt"].(string); s != "" {
			h.prompts = append(h.prompts, s)
		}
		h.pmu.Unlock()
		return json.Marshal(map[string]any{
			"session": proto.Session{
				MachineID: h.Machine, SessionID: "worker-started",
				Cwd: "/code/shared", Status: proto.StatusWorking, Agent: "claude", Launcher: "claude",
			},
		})
	}
	return h.kbHelloNode.DeviceCall(ctx, p)
}

func (h *dirContextHub) lastPrompt() string {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	if len(h.prompts) == 0 {
		return ""
	}
	return h.prompts[len(h.prompts)-1]
}

// End-to-end verification for #53610:
//   - Leader snapshots and compaction recovery load strictly the leader's own direction_context (with or without a KB project).
//   - Direction-bound Workers (by leader supervision or explicit todo direction_id) get ONLY their own direction notes and
//     direction_context, never sibling directions filed under the same project.
//   - Unbound project work preserves project-wide direction notes fallback without leaking direction_context.
func TestDirectionNotesIsolationAndDirectionContextEndToEnd(t *testing.T) {
	ctx := t.Context()
	st := dirContextStore{newMemTodoStore()}
	now := time.Now().UTC()

	seedProfileRaw(t, st, "main-0001", []string{"dir-alpha", "dir-beta", "dir-solo"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-alpha": map[string]any{"machine_id": "mac", "name": "Alpha", "project": "shared-app", "by": "user", "at": now, "notes": "ALPHA_ONLY_NOTE"},
		"dir-beta":  map[string]any{"machine_id": "mac", "name": "Beta", "project": "shared-app", "by": "user", "at": now, "notes": "BETA_ONLY_NOTE"},
		"dir-solo":  map[string]any{"machine_id": "mac", "name": "Solo", "by": "user", "at": now},
	})

	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: kbStore}
	if _, err := eng.Apply(kb.KindProject, "shared-app", kb.Update{
		Name: "Shared App",
		Kind: "long",
	}); err != nil {
		t.Fatal(err)
	}
	pr, _ := eng.Store.Project("shared-app")
	pr.Dirs = []string{"mac:/code/shared"}
	if err := eng.Store.PutProject(pr); err != nil {
		t.Fatal(err)
	}

	base := g.Inventory("mac")
	base.Rows = []proto.Session{
		idleAssistant("main-0001"),
		idleAssistant("dir-alpha"),
		idleAssistant("dir-beta"),
		idleAssistant("dir-solo"),
	}
	hn := &handoffNode{Node: base}
	hub := &dirContextHub{kbHelloNode: &kbHelloNode{handoffNode: hn}}
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     hub,
		Devices: &handoffDevices{node: hn},
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
	})

	// 1. Leader context & compaction recovery strictly isolate direction_context across siblings and project-less leaders.
	alphaCtx := svc.Context(ctx, assistant.ContextParams{MachineID: "mac", SessionID: "dir-alpha", RecoveryID: "rec-alpha"})
	if !strings.Contains(alphaCtx.Text, "Alpha workspace: /ws/alpha-only") ||
		!strings.Contains(alphaCtx.Recovery, "Alpha workspace: /ws/alpha-only") ||
		strings.Contains(alphaCtx.Text, "Beta workspace") || strings.Contains(alphaCtx.Recovery, "Beta workspace") {
		t.Fatalf("dir-alpha leader context leaked sibling or missed own direction_context:\ntext=%s\nrec=%s", alphaCtx.Text, alphaCtx.Recovery)
	}
	soloCtx := svc.Context(ctx, assistant.ContextParams{MachineID: "mac", SessionID: "dir-solo", RecoveryID: "rec-solo"})
	if !strings.Contains(soloCtx.Text, "Solo workspace: /ws/solo-only") ||
		!strings.Contains(soloCtx.Recovery, "Solo workspace: /ws/solo-only") ||
		strings.Contains(soloCtx.Text, "Alpha workspace") || strings.Contains(soloCtx.Recovery, "Alpha workspace") {
		t.Fatalf("dir-solo leader context mismatch:\ntext=%s\nrec=%s", soloCtx.Text, soloCtx.Recovery)
	}
	if wrong := svc.Context(ctx, assistant.ContextParams{MachineID: "other-mac", SessionID: "dir-alpha", RecoveryID: "rec-wrong"}); strings.Contains(wrong.Text, "Alpha workspace") || wrong.Recovery != "" {
		t.Fatalf("wrong machine received direction_context: %+v", wrong)
	}

	// 2. Bound Worker started by dir-alpha receives ONLY dir-alpha's notes and direction_context.
	startArgs := func(todoID, prompt string) json.RawMessage {
		m := map[string]any{"machine": "mac", "cwd": "/code/shared", "prompt": prompt, "readonly": true}
		if todoID != "" {
			m["todo_id"] = todoID
		}
		b, _ := json.Marshal(m)
		return b
	}
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "agent_start", MachineID: "mac", SessionID: "dir-alpha", Arguments: startArgs("", "Fix alpha bug")}); res.IsError {
		t.Fatalf("dir-alpha agent_start failed: %+v", res)
	}
	gotAlpha := hub.lastPrompt()
	if !strings.Contains(gotAlpha, "ALPHA_ONLY_NOTE") || !strings.Contains(gotAlpha, "Alpha workspace: /ws/alpha-only") ||
		strings.Contains(gotAlpha, "BETA_ONLY_NOTE") || strings.Contains(gotAlpha, "Beta workspace") {
		t.Fatalf("dir-alpha worker leaked sibling direction:\n%s", gotAlpha)
	}

	// 3. Worker started from main on a todo with explicit direction_id=dir-beta (no leader supervision) gets ONLY
	// dir-beta's notes and direction_context—never dir-alpha's.
	if res := svc.Tool(ctx, assistant.ToolCall{
		Name: "task_create", MachineID: "mac", SessionID: "main-0001",
		Arguments: json.RawMessage(`{"title":"Beta task","direction_id":"dir-beta"}`),
	}); res.IsError {
		t.Fatalf("task_create failed: %+v", res)
	}
	todoID := ""
	st.tmu.Lock()
	for id, row := range st.todos {
		if row.Title == "Beta task" {
			todoID = id
			break
		}
	}
	st.tmu.Unlock()
	if todoID == "" {
		t.Fatalf("task_create did not store Beta task")
	}
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "agent_start", MachineID: "mac", SessionID: "main-0001", Arguments: startArgs(todoID, "Fix beta bug")}); res.IsError {
		t.Fatalf("explicit direction_id agent_start failed: %+v", res)
	}
	gotBeta := hub.lastPrompt()
	if !strings.Contains(gotBeta, "BETA_ONLY_NOTE") || !strings.Contains(gotBeta, "Beta workspace: /ws/beta-only") ||
		strings.Contains(gotBeta, "ALPHA_ONLY_NOTE") || strings.Contains(gotBeta, "Alpha workspace") {
		t.Fatalf("explicit direction_id worker leaked sibling direction:\n%s", gotBeta)
	}

	// 4. Bound direction whose own notes are cleared still never falls back to sibling notes while keeping direction_context.
	clearRec := httptest.NewRecorder()
	svc.ServeHTTP(clearRec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/dir-alpha/notes", strings.NewReader(`{"notes":""}`)))
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clear dir-alpha notes: %d %s", clearRec.Code, clearRec.Body.String())
	}
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "agent_start", MachineID: "mac", SessionID: "dir-alpha", Arguments: startArgs("", "Alpha without notes")}); res.IsError {
		t.Fatalf("dir-alpha without notes agent_start failed: %+v", res)
	}
	gotAlphaNoNotes := hub.lastPrompt()
	if !strings.Contains(gotAlphaNoNotes, "Alpha workspace: /ws/alpha-only") ||
		strings.Contains(gotAlphaNoNotes, "BETA_ONLY_NOTE") || strings.Contains(gotAlphaNoNotes, "Beta workspace") {
		t.Fatalf("bound worker without own notes leaked sibling or missed direction_context:\n%s", gotAlphaNoNotes)
	}
	restoreRec := httptest.NewRecorder()
	svc.ServeHTTP(restoreRec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/dir-alpha/notes", strings.NewReader(`{"notes":"ALPHA_ONLY_NOTE"}`)))
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("restore dir-alpha notes: %d %s", restoreRec.Code, restoreRec.Body.String())
	}

	// 5. Unbound Worker started from main in /code/shared preserves project-wide notes fallback without direction_context.
	if res := svc.Tool(ctx, assistant.ToolCall{Name: "agent_start", MachineID: "mac", SessionID: "main-0001", Arguments: startArgs("", "Unbound shared work")}); res.IsError {
		t.Fatalf("unbound agent_start failed: %+v", res)
	}
	gotUnbound := hub.lastPrompt()
	if !strings.Contains(gotUnbound, "ALPHA_ONLY_NOTE") || !strings.Contains(gotUnbound, "BETA_ONLY_NOTE") ||
		strings.Contains(gotUnbound, "Alpha workspace") || strings.Contains(gotUnbound, "Beta workspace") {
		t.Fatalf("unbound project fallback unexpected:\n%s", gotUnbound)
	}
}
