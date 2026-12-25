package gates_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEvaluateHubToolBoundaryConstraints(t *testing.T) {
	// Inactive constraints allow all tools.
	if denied, reason := gates.EvaluateHubTool(nil, "mail_send", json.RawMessage(`{}`), true, true, false); denied {
		t.Fatalf("nil constraints denied mail_send: %s", reason)
	}

	// no_outward_send blocks external sends and non-readonly connector tools while allowing supervision/reads.
	outward := &proto.BoundaryConstraints{NoOutwardSend: true}
	for _, tc := range []struct {
		name        string
		isConnector bool
		known       bool
		readOnly    bool
		wantDenied  bool
	}{
		{"mail_send", true, true, false, true},
		{"mcp__persona__mail_send", true, true, false, true},
		{"imessage_send", true, true, false, true},
		{"lark_send_message", true, true, false, true},
		{"channel_reply", false, false, false, true},
		{"larkx_reply", false, false, false, true},
		{"a2a_send", false, false, false, true},
		{"phone_notify", false, false, false, true},
		{"outbound_doc_prepare", false, false, false, true},
		{"mail_list", true, true, true, false},
		{"lark_search", true, true, true, false},
		{"report_to_supervisor", false, false, false, false},
		{"todo_decisions", false, false, false, false},
		{"todo_decision_add", false, false, false, false},
		{"kb_get", false, false, false, false},
	} {
		denied, reason := gates.EvaluateHubTool(outward, tc.name, json.RawMessage(`{}`), tc.isConnector, tc.known, tc.readOnly)
		if denied != tc.wantDenied {
			t.Errorf("no_outward_send tool %q: denied=%v (%s), want %v", tc.name, denied, reason, tc.wantDenied)
		}
	}

	// no_file_writes blocks hub file/knowledge write tools.
	noWrites := &proto.BoundaryConstraints{NoFileWrites: true}
	for _, tool := range []string{"file_transfer", "browser_fetch_download", "kb_write"} {
		if denied, _ := gates.EvaluateHubTool(noWrites, tool, json.RawMessage(`{}`), false, false, false); !denied {
			t.Errorf("no_file_writes should deny %q", tool)
		}
	}
	if denied, reason := gates.EvaluateHubTool(noWrites, "report_to_supervisor", json.RawMessage(`{}`), false, false, false); denied {
		t.Errorf("no_file_writes should allow report_to_supervisor: %s", reason)
	}

	// no_git_push_merge blocks PR merge / git push MCP tools.
	noGit := &proto.BoundaryConstraints{NoGitPushMerge: true}
	if denied, _ := gates.EvaluateHubTool(noGit, "github_pr_merge", json.RawMessage(`{}`), true, true, false); !denied {
		t.Error("no_git_push_merge should deny github_pr_merge")
	}

	// denied_tools blocks explicitly listed tools including namespaced MCP variants.
	deniedTools := &proto.BoundaryConstraints{DeniedTools: []string{"task_spawn", "kb_get"}}
	for _, tool := range []string{"task_spawn", "mcp__persona__kb_get", "KB_GET"} {
		if denied, _ := gates.EvaluateHubTool(deniedTools, tool, json.RawMessage(`{}`), false, false, false); !denied {
			t.Errorf("denied_tools should deny %q", tool)
		}
	}

	// Malformed persisted constraints fail closed.
	corrupt := &proto.BoundaryConstraints{NoFileWrites: true, WritableRoots: []string{"/work/repo"}}
	if denied, _ := gates.EvaluateHubTool(corrupt, "kb_get", json.RawMessage(`{}`), false, false, false); !denied {
		t.Error("malformed constraints must fail closed")
	}
}

func TestValidatePlanBoundaryInheritsParentConstraints(t *testing.T) {
	parent := &proto.BoundaryConstraints{
		NoOutwardSend: true,
		WritableRoots: []string{"/work/repo"},
	}
	child := &proto.BoundaryConstraints{
		NoGitPushMerge: true,
		WritableRoots:  []string{"/work/repo/sub"},
	}
	got, err := gates.ValidatePlanBoundary(child, parent)
	if err != nil {
		t.Fatalf("ValidatePlanBoundary: %v", err)
	}
	if !got.NoOutwardSend || !got.NoGitPushMerge || len(got.WritableRoots) != 1 || got.WritableRoots[0] != "/work/repo/sub" {
		t.Fatalf("unexpected effective boundary: %+v", got)
	}
}
