package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestSchemaAdvertisementThroughServe(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	raw := json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","description":"Short title"}}}`)
	tools := []proto.Tool{{Name: "ask_user", InputSchema: raw}, {Name: "todo_create", Description: "Create a task", InputSchema: raw, DeferLoading: true}}
	rec := installFoldRecorder(t, foldReplyBody(t, "", true, tools), nil)
	c := newSOTATestClient(t)
	const direct = `{"name":"ask_user","arguments":{}}`
	const folded = `{"name":"persona_tool_call","arguments":{"name":"todo_create","arguments":{"title":"Example"}}}`
	c.request(1, "tools/list", `{}`)
	c.request(2, "tools/call", direct)
	c.request(3, "tools/call", folded)
	for i, mode := range []string{"false", "true"} {
		r := c.request(4+2*i, "tools/call", `{"name":"persona_tools_search","arguments":{"names":["todo_create"],"compact":`+mode+`}}`)
		var found struct{ Tools []sotaListedTool }
		if len(r.Result.Content) == 0 || json.Unmarshal([]byte(r.Result.Content[0].Text), &found) != nil || len(found.Tools) != 1 {
			t.Fatalf("search: %+v", r)
		}
		c.request(5+2*i, "tools/call", folded)
		calls := rec.callRequests()
		if len(calls) != 3+i || calls[0]["client_schema_hash"] != toolschema.Fingerprint(raw) || calls[1]["client_schema_hash"] != nil {
			t.Fatalf("direct or unseen: %v", calls)
		}
		call := calls[2+i]
		if call["client_schema_hash"] != toolschema.Fingerprint(found.Tools[0].InputSchema) || (call["client_schema_compact"] == true) != (i == 1) {
			t.Fatalf("discovered: %v", call)
		}
		args, _ := json.Marshal(call["args"])
		if string(args) != `{"title":"Example"}` {
			t.Fatalf("business arguments changed: %s", args)
		}
	}
}

func TestSchemaOutdatedReturnsFreshDeclaration(t *testing.T) {
	body, _ := json.Marshal(proto.ErrorResult(toolschema.Outdated, "recommend required", 0))
	rec := installFoldRecorder(t, foldReplyBody(t, "", false, []proto.Tool{{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object","properties":{"recommend":{"type":"string"}}}`)}}), body)
	c := newSOTATestClient(t)
	r := c.request(1, "tools/call", `{"name":"ask_user","arguments":{}}`)
	if len(r.Result.Content) != 2 || !strings.Contains(r.Result.Content[1].Text, `"recommend"`) || len(rec.callRequests()) != 1 {
		t.Fatalf("retry advice: %+v", r)
	}
}
