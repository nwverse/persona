package exttest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// CheckMCPTools holds each tool the manifest contributes under the mcp_tools point to the mcp_tools protocol
// (schema/extension/mcp_tools.schema.json; docs/extensions/extensions.md "Assistant tools (`mcp_tools`, #13401)"),
// as CheckConnectors does for connectors:
//
//   - mcp_tools.call naming a tool the program does not have answers no_contribution;
//   - every declared read tool answers mcp_tools.call with a schema-valid wire.MCPToolCallResult, or refuses with any
//     code other than unknown_method / no_contribution (a backend the test machine cannot reach is a fine refusal);
//   - every declared write tool answers mcp_tools.describe with a non-blank summary, or refuses with such a code.
//
// It never calls mcp_tools.do: a write runs only after the owner approves the card the describe text builds, and the
// hub's own check is stricter still (`personad extension test`). Every message both ways the schemas describe is held
// to them by Host.Call. It returns the started host.
func CheckMCPTools(t testing.TB, manifest []byte, run Run, config ...json.RawMessage) *Host {
	t.Helper()
	h := Start(t, manifest, run, config...)
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	tools := m.Contributes.McpTools
	if len(tools) == 0 {
		t.Fatal("the manifest contributes no mcp_tools")
	}
	callMethod := ext.MCPToolsNamespace + ".call"
	describeMethod := ext.MCPToolsNamespace + ".describe"

	// A tool name the manifest does not declare: the program routes by the call's contribution (the tool id) and
	// answers no_contribution, as the hub's registry does before it wakes a program.
	if err := h.call(callMethod, wire.MCPToolCallParams{Contribution: "no_such_tool"}, nil); code(err) != wire.ErrorCodeNoContribution {
		t.Errorf("mcp_tools.call of a tool it does not have: want %s, got %v", wire.ErrorCodeNoContribution, err)
	}

	// An empty object is the arguments of a tool whose input_schema has no required fields; the hub forwards args
	// unread, so the check only needs a valid JSON object.
	emptyArgs := wire.MCPToolArguments(json.RawMessage(`{}`))
	for _, tool := range tools {
		params := wire.MCPToolCallParams{Contribution: tool.ID, Args: emptyArgs}
		if tool.Access == wire.MCPToolAccessWrite {
			var described wire.MCPToolDescribeResult
			err := h.Call(describeMethod, params, &described)
			if err == nil {
				if strings.TrimSpace(described.Summary) == "" {
					t.Errorf("mcp_tools.describe for write tool %s: the summary is blank", tool.ID)
				}
				continue
			}
			mcpToolRefusalOK(t, "describe", string(tool.ID), err)
			continue
		}
		var result wire.MCPToolCallResult
		err := h.Call(callMethod, params, &result)
		if err == nil {
			continue
		}
		mcpToolRefusalOK(t, "call", string(tool.ID), err)
	}
	return h
}

// mcpToolRefusalOK reports a call error the conformance check cannot accept: a program that does not know the
// mcp_tools methods (unknown_method) or the declared tool (no_contribution) fails its own manifest. Any other coded
// refusal is the tool's backend saying it cannot run here; an error without a message is not for people. A non-protocol
// error is a test failure.
func mcpToolRefusalOK(t testing.TB, method, toolID string, err error) {
	t.Helper()
	var e *ext.Error
	switch {
	case errors.As(err, &e) && (e.Code == wire.ErrorCodeUnknownMethod || e.Code == wire.ErrorCodeNoContribution):
		t.Errorf("mcp_tools %s: tool %s answered %s for what its manifest declares", method, toolID, e.Code)
	case errors.As(err, &e) && e.Message == "":
		t.Errorf("mcp_tools %s: tool %s: an error without a message (it is for people)", method, toolID)
	case !errors.As(err, &e):
		t.Fatalf("mcp_tools %s: tool %s: %v", method, toolID, err)
	}
}
