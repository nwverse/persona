package agy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyParentSubagentExtractionEdgeCases(t *testing.T) {
	const (
		parentID          = "11111111-2222-4333-8444-555555555555"
		subAfterSystem    = "aaaaaaaa-9999-4111-8222-333333333301"
		unrelatedReadFile = "bbbbbbbb-9999-4111-8222-333333333302"
		subAfterCkpt      = "aaaaaaaa-9999-4111-8222-333333333303"
		subEncodedSend    = "aaaaaaaa-9999-4111-8222-333333333304"
		subEncodedManage  = "aaaaaaaa-9999-4111-8222-333333333305"
		subExternalNotice = "aaaaaaaa-9999-4111-8222-333333333306"
		subHeaderNotice   = "aaaaaaaa-9999-4111-8222-333333333307"
	)
	root := t.TempDir()
	extOut := filepath.Join(root, "brain", parentID, ".system_generated", "steps", "12", "output.txt")
	if err := os.MkdirAll(filepath.Dir(extOut), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, extOut, "Created At: 2026-12-10T08:00:00Z\nOutput:\nconversationId: "+subExternalNotice+"\n")
	extPreview := fmt.Sprintf(
		"The tool's output was truncated due to being too long. You can find the full output in a file at file://%s.\n\nPreview without UUID.",
		filepath.ToSlash(extOut),
	)
	headerExtOut := filepath.Join(root, "brain", parentID, ".system_generated", "steps", "14", "output.txt")
	if err := os.MkdirAll(filepath.Dir(headerExtOut), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, headerExtOut, "Created At: 2026-12-10T08:01:00Z\nCompleted At: 2026-12-10T08:01:01Z\nOutput:\nconversationId: "+subHeaderNotice+"\n")
	headerExtPreview := fmt.Sprintf(
		"Created At: 2026-12-10T08:01:00Z\nCompleted At: 2026-12-10T08:01:01Z\nThe tool's output was truncated due to being too long. You can find the full output in a file at file://%s.\n\nPreview without UUID.",
		filepath.ToSlash(headerExtOut),
	)

	parentTranscript := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"work"}`,
		// 1. Parallel [invoke_subagent, read_file]: read_file finishes first (index 3),
		//    then SYSTEM_MESSAGE (index 4), then shifted invoke_subagent result (index 5).
		`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"sub"}},{"name":"read_file","args":{"Path":"a.go"}}]}`,
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","content":"file mentions %s"}`, unrelatedReadFile),
		`{"step_index":4,"type":"SYSTEM_MESSAGE","content":"background task finished"}`,
		fmt.Sprintf(`{"step_index":5,"type":"GENERIC","content":"Subagent started: conversationId=%s"}`, subAfterSystem),
		// 2. Intervening CHECKPOINT shifts GENERIC step index for parallel [invoke_subagent, read_file].
		`{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"ckpt"}},{"name":"read_file","args":{"Path":"b.go"}}]}`,
		`{"step_index":7,"type":"CHECKPOINT","content":"compacted"}`,
		fmt.Sprintf(`{"step_index":8,"type":"GENERIC","content":"conversationId: %s"}`, subAfterCkpt),
		// 3. Double-JSON-encoded send_message.Recipient and manage_subagents.ConversationIds.
		fmt.Sprintf(`{"step_index":9,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"hi\""}},{"name":"manage_subagents","args":{"Action":"\"kill\"","ConversationIds":%q}}]}`,
			fmt.Sprintf("%q", subEncodedSend), fmt.Sprintf("[%q]", subEncodedManage)),
		// 4. Externalized invoke_subagent output notice without truncated_fields (and must not add parentID from file:// path).
		`{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"ext"}}]}`,
		fmt.Sprintf(`{"step_index":12,"type":"GENERIC","content":%q}`, extPreview),
		// 5. Header-wrapped (Created At / Completed At) externalized invoke_subagent output notice without truncated_fields.
		`{"step_index":13,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Prompt":"ext-hdr"}}]}`,
		fmt.Sprintf(`{"step_index":14,"type":"GENERIC","content":%q}`, headerExtPreview),
	}, "\n") + "\n"
	writeExport(t, root, parentID, parentTranscript)

	l := &Local{}
	info := l.ParentSubagentsOf(root, parentID)
	if !info.HasInvoke {
		t.Fatalf("expected hasInvoke=true")
	}
	for _, want := range []string{subAfterSystem, subAfterCkpt, subEncodedSend, subEncodedManage, subExternalNotice, subHeaderNotice} {
		if !info.Children[want] {
			t.Errorf("missing expected child subagent %s in extracted children: %v", want, info.Children)
		}
	}
	if info.Children[unrelatedReadFile] {
		t.Errorf("unrelated UUID %s from read_file result must not be treated as child subagent", unrelatedReadFile)
	}
	if info.Children[parentID] {
		t.Errorf("parent conversation UUID %s from external output file path must not be added as a child subagent", parentID)
	}
}
