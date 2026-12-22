package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/taskconversation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type kbSearchEngine struct {
	assistant.ExtensionTools
	configured bool
	failure    string
	reads      []wire.MemoryEntriesParams
	entries    []wire.MemoryEntry
}

func (*kbSearchEngine) ConnectorTool(string) bool      { return false }
func (*kbSearchEngine) ToolAccess(string) (bool, bool) { return false, false }
func (*kbSearchEngine) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}
func (*kbSearchEngine) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (e *kbSearchEngine) PrimaryMemoryConfigured() bool { return e.configured }
func (*kbSearchEngine) MemorySourcesGeneration() uint64 { return 1 }
func (*kbSearchEngine) MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	return nil
}
func (e *kbSearchEngine) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	e.reads = append(e.reads, p)
	switch e.failure {
	case "unavailable":
		return []extmgr.MemorySourceRead{{Err: errors.New("fixture unavailable")}}
	case "timeout":
		<-ctx.Done()
		return []extmgr.MemorySourceRead{{Err: ctx.Err()}}
	}
	return []extmgr.MemorySourceRead{{Extension: "sample-memory", Contribution: "notes", Dataset: "sample", SceneMatched: true,
		Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: e.entries}}}}
}

func TestKBSearchPrimaryEngineThroughHTTPAndMCP(t *testing.T) {
	for _, mode := range []string{"legacy", "unified"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PERSONA_MEMORY_RECALL_PORT", mode)
			testKBSearchPrimaryEngine(t, mode == "unified")
		})
	}
}

func testKBSearchPrimaryEngine(t *testing.T, scoped bool) {
	t.Helper()
	ctx := t.Context()
	const machine, main, worker = "server", "owner-chat", "task-worker"
	const query = "fruit preserving"
	const doc = "preserving-manual"
	const published = "topics/kitchen/agent-notes.md"
	const literal = "topics/preserving/agent-notes.md"
	const unrelated = "topics/baking/agent-notes.md"
	const outsideScope = "topics/workshop/agent-notes.md"
	const memoryText = "Use pectin when making jam."
	const alwaysShared = "---\nagent_notes:\n  always: true\n---\n"
	const publishedText = alwaysShared + "Published notes about making jam."
	dir := t.TempDir()
	archive, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := archive.PutItem(&kb.Item{Kind: kb.KindDoc, ID: doc, Title: query, Content: "The archive's fruit preserving directions."}); err != nil {
		t.Fatal(err)
	}
	if err := archive.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "sensitive-doc", Title: "Private archive document", Sensitive: true}); err != nil {
		t.Fatal(err)
	}
	writeNote := func(path, text string) {
		t.Helper()
		file := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeNote(literal, alwaysShared+"Published fruit preserving checklist.")
	writeNote(published, publishedText)
	writeNote(unrelated, "Published notes about baking.")
	writeNote(outsideScope, "Notes for a different repository.")
	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: machine, Online: true, Reachable: true})}
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, settings.ProfileKey, assistant.Settings{MachineID: machine, Main: main, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(s.Close)
	start := func(session string, task bool) proto.Session {
		t.Helper()
		row, err := s.Start(ctx, assistant.StartParams{Text: "Preserve fruit", MachineID: machine, NewSessionID: session, Origin: assistant.OriginUser, Task: task})
		if err != nil {
			t.Fatalf("start %s: %v", session, err)
		}
		return row
	}
	start(main, false)
	task := taskconversation.ID(start("task-chat", true))
	if err := s.LinkTodoAgent(ctx, task, machine, worker, "Worker", "/workspace", "codex"); err != nil {
		t.Fatal(err)
	}
	engine := &kbSearchEngine{entries: []wire.MemoryEntry{
		{ID: "visible", Text: memoryText, SourceRef: "docs/" + doc + ".json", Status: "active", Rank: 10, Who: &wire.MemoryWho{Mode: "limited", Executors: []string{"main"}}},
		{ID: "space", Text: "Outside this space", Status: "active", OriginSpace: "private"},
		{ID: "sensitive", Text: "Sensitive search candidate", Status: "active", Categories: []string{"finance"}},
		{ID: "sensitive-ref", Text: "Candidate linked to a sensitive document", Status: "active", SourceRef: "docs/sensitive-doc.json"},
		{ID: "shared", Text: "Internal provider text", SourceRef: published, Status: "active", Where: taskSearchPlace(task)},
		{ID: "wrong-task", Text: "Different task candidate", SourceRef: unrelated, Status: "active", Where: taskSearchPlace("todo-other")},
		{ID: "outside-scope", Text: "Unmatched published note", SourceRef: outsideScope, Status: "active", Where: taskSearchPlace(task)},
		{ID: "unpublished", Text: "Unpublished search candidate", SourceRef: "topics/kitchen/summary.md", Status: "active"},
	}}
	s.SetExtensions(engine)
	httpSearch := func(suffix, role string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/kb-search?q=fruit+preserving&kind=docs"+suffix, nil)
		r.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	call := func(session, name, args string, assistantCall bool) proto.ToolResult {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"session_id": session, "assistant": assistantCall,
			"caller_cwd": "/workspace", "name": name, "args": json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := s.NodeRequest(ctx, machine, "mcp.call", raw)
		result, ok := out.(proto.ToolResult)
		if !handled || err != nil || !ok || len(result.Content) == 0 {
			t.Fatalf("%s: handled=%t err=%v result=%+v", name, handled, err, out)
		}
		return result
	}
	toolText := func(session, name, args string, assistantCall bool) string {
		t.Helper()
		result := call(session, name, args, assistantCall)
		if result.IsError {
			t.Fatalf("%s: %+v", name, result)
		}
		return result.Content[0].Text
	}
	mcp := func() string { return toolText(main, "kb_search", `{"query":"fruit preserving","kind":"docs"}`, true) }
	agent := func() string {
		return toolText(worker, assistantwire.KBAgentSearch, `{"query":"fruit preserving","scope":"topics"}`, false)
	}
	get := func() string { return toolText(main, "kb_get", `{"kind":"docs","id":"preserving-manual"}`, true) }
	plain, ranked, tiered, mcpPlain, agentPlain, archiveText := httpSearch("", "full"), httpSearch("&results=1", "full"), httpSearch("&results=1&tiered=1", "full"), mcp(), agent(), get()
	if len(engine.reads) != 0 || !strings.Contains(plain, doc) || !strings.Contains(mcpPlain, doc) || !strings.Contains(agentPlain, literal) ||
		!strings.Contains(archiveText, "The archive's fruit preserving directions.") {
		t.Fatalf("unexpected baseline: %s %s %s %s", plain, mcpPlain, agentPlain, archiveText)
	}
	engine.configured = true
	for _, result := range []string{httpSearch("", "full"), httpSearch("&results=1", "full"), httpSearch("&results=1&tiered=1", "full"), mcp()} {
		for _, want := range []string{"semantic_results", "sample-memory", doc, memoryText} {
			if !strings.Contains(result, want) {
				t.Fatalf("missing %q: %s", want, result)
			}
		}
		for _, hidden := range []string{"Outside this space", "Sensitive search candidate", "Different task candidate", "Candidate linked to a sensitive document"} {
			if strings.Contains(result, hidden) {
				t.Fatalf("exposed %q: %s", hidden, result)
			}
		}
	}
	var result struct {
		Paths []string                        `json:"paths"`
		Hits  []assistantwire.KBSemanticMatch `json:"semantic_results"`
	}
	wantPaths := []string{published}
	if !scoped {
		wantPaths = append(wantPaths, outsideScope)
	}
	if got := agent(); json.Unmarshal([]byte(got), &result) != nil || !slices.Equal(result.Paths, []string{literal}) || len(result.Hits) != len(wantPaths) {
		t.Fatalf("worker scope or payload changed: %s", got)
	}
	var hitPaths []string
	for _, hit := range result.Hits {
		if hit.Text != "" || hit.ID != "" || hit.Engine != "sample-memory" {
			t.Fatalf("worker received unapproved provider payload: %+v", hit)
		}
		hitPaths = append(hitPaths, hit.Path)
	}
	slices.Sort(hitPaths)
	slices.Sort(wantPaths)
	if !slices.Equal(hitPaths, wantPaths) {
		t.Fatalf("worker semantic paths = %v, want %v", hitPaths, wantPaths)
	}
	reads := len(engine.reads)
	if get() != archiveText || toolText(worker, assistantwire.KBAgentRead, `{"path":"topics/kitchen/agent-notes.md"}`, false) != publishedText ||
		strings.Contains(httpSearch("", "extension"), "semantic_results") || len(engine.reads) != reads {
		t.Fatal("raw reads or the extension route called the engine")
	}
	if r := call(worker, assistantwire.KBAgentRead, `{"path":"topics/workshop/agent-notes.md"}`, false); r.IsError != scoped || len(engine.reads) != reads {
		t.Fatalf("worker archive permission changed: %+v", r)
	}
	if r := call("unlinked", assistantwire.KBAgentSearch, `{"query":"fruit preserving"}`, false); !r.IsError || len(engine.reads) != reads {
		t.Fatal("unlinked worker was admitted to search")
	}
	for _, p := range engine.reads {
		if p.Query != query || p.Space != "" || len(p.Projects) != 0 {
			t.Fatalf("query was not scoped by the manager: %+v", p)
		}
	}
	for _, failure := range []string{"unavailable", "timeout"} {
		t.Run(failure, func(t *testing.T) {
			engine.failure = failure
			if httpSearch("", "full") != plain || httpSearch("&results=1", "full") != ranked || httpSearch("&results=1&tiered=1", "full") != tiered ||
				mcp() != mcpPlain || agent() != agentPlain {
				t.Fatal("failed recall changed the original responses")
			}
		})
	}
}

func taskSearchPlace(id string) *wire.MemoryWhere {
	return &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "task", ID: wire.MemoryPlaceID(id)}}}
}
