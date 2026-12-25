package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A program that asks for the plain list gets the tools as the node lists them, and results whole.
func TestPlainListsEveryToolAsItIs(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_MCP_PLAIN", "1")
	dial := dialNode
	t.Cleanup(func() { dialNode = dial })
	schema := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)
	long := proto.TextResult(strings.Repeat("a line\n", 30_000), false)
	var asked map[string]any
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		asked = req.(map[string]any)
		return json.Marshal(assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Folding: true, CodeMode: true, CodeModeLevel: "primary",
			Tools: []proto.Tool{{Name: "example_first", Description: "one", InputSchema: schema}, {Name: "example_later", Description: "two", InputSchema: schema, DeferLoading: true},
				{Name: clipboardSetTool, Description: "three", InputSchema: schema}}}})
	}
	got, rerr := handle(t.Context(), "test", request{Method: "tools/list"})
	if rerr != nil {
		t.Fatal(rerr)
	}
	raw, _ := json.Marshal(got)
	var list struct {
		Tools []struct {
			Name, Description string
			InputSchema       json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range list.Tools {
		names = append(names, tool.Name+": "+tool.Description)
		if string(tool.InputSchema) != string(schema) {
			t.Errorf("%s takes %s, want %s", tool.Name, tool.InputSchema, schema)
		}
	}
	if want := "example_first: one, example_later: two, " + clipboardSetTool + ": three"; strings.Join(names, ", ") != want {
		t.Errorf("lists %q, want %q", strings.Join(names, ", "), want)
	}
	if asked["with_sota_surface"] != nil {
		t.Error("asks for a list made for another program")
	}
	got, rerr = handle(t.Context(), "test", request{Method: "initialize", Params: json.RawMessage(`{}`)})
	if rerr != nil || got.(map[string]any)["instructions"] != "" {
		t.Errorf("initialize = %v, %v, want no instructions", got, rerr)
	}
	res := long
	res.Content = append(res.Content[:0:0], long.Content...)
	guardToolResult("example_first", &res)
	if res.Content[0].Text != long.Content[0].Text {
		t.Error("cuts a long result")
	}
}
