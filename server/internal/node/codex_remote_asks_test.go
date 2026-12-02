package node

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func codexRemoteAskFixture(t *testing.T) (*Node, *fakeHub, *remoteFixture, *codexRemote, string) {
	t.Helper()
	n := remoteTestNode(t)
	hub := withFakeHub(t, n)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "asks", remoteRaw)
	f.mu.Lock()
	f.threadModel, f.threadEffort = "example", "high"
	f.mu.Unlock()
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.attachCodex(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	return n, hub, f, c, id
}

func codexRemoteAskMessage(method string, params map[string]any) codexMessage {
	data, _ := json.Marshal(params)
	return codexMessage{ID: json.RawMessage(`17`), Method: method, Params: data}
}

func codexRemoteAskAnswer(t *testing.T, hub *fakeHub, f *remoteFixture, c *codexRemote, m codexMessage, res proto.Resolution) (proto.Interaction, map[string]any) {
	t.Helper()
	hub.mu.Lock()
	hub.answer = func(proto.Interaction) proto.Resolution { return res }
	hub.mu.Unlock()
	c.message(m)
	waitFor(t, "explicit app-server reply", func() bool { return f.replyCount() == 1 })
	f.mu.Lock()
	reply := f.replies[0]
	f.mu.Unlock()
	var result map[string]any
	if reply.Error != nil || string(reply.ID) != string(m.ID) || json.Unmarshal(reply.Result, &result) != nil {
		t.Fatalf("invalid reply: %+v", reply)
	}
	return hub.interactions()[0], result
}

func TestCodexRemoteApprovalAmendmentsAndCancel(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		res  proto.Resolution
		want any
	}{
		{"allow once", proto.Resolution{Allow: &yes}, "accept"},
		{"deny once", proto.Resolution{Allow: &no}, "decline"},
		{"execpolicy", proto.Resolution{Allow: &yes, Always: true}, map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": []any{"go", "test"}}}},
		{"network allow", proto.Resolution{Allow: &yes, Always: true}, map[string]any{"applyNetworkPolicyAmendment": map[string]any{"network_policy_amendment": map[string]any{"action": "allow", "host": "example.com"}}}},
		{"network deny", proto.Resolution{Allow: &no, Always: true}, map[string]any{"applyNetworkPolicyAmendment": map[string]any{"network_policy_amendment": map[string]any{"action": "deny", "host": "example.com"}}}},
		{"cancel", proto.Resolution{Cancel: true}, "cancel"},
		{"deny and interrupt", proto.Resolution{Allow: &no, Action: "cancel", Message: "Stop this task."}, "cancel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			params := map[string]any{"threadId": remoteRaw, "itemId": "command", "command": "go test ./..."}
			if strings.HasPrefix(tc.name, "network") {
				params["proposedNetworkPolicyAmendments"] = []any{map[string]any{"action": "allow", "host": "example.com"}, map[string]any{"action": "deny", "host": "example.com"}}
			} else {
				params["proposedExecpolicyAmendment"] = []string{"go", "test"}
			}
			m := codexRemoteAskMessage("item/commandExecution/requestApproval", params)
			ix, result := codexRemoteAskAnswer(t, hub, f, c, m, tc.res)
			if ix.Kind != proto.IxPermission || ix.ToolName != "Bash" || ix.ToolUseID != "command" || !reflect.DeepEqual(result["decision"], tc.want) {
				t.Fatalf("approval: interaction=%+v reply=%v", ix, result)
			}
			c.request(m)
			if len(hub.interactions()) != 1 || f.replyCount() != 1 || f.count("turn/start") != 0 {
				t.Fatal("approval was answered twice or cancellation sent feedback as a turn")
			}
		})
	}
}

func TestCodexRemoteLegacyApprovals(t *testing.T) {
	yes, no := true, false
	for _, method := range []string{"execCommandApproval", "applyPatchApproval"} {
		for _, tc := range []struct {
			name string
			res  proto.Resolution
			want any
		}{
			{"approve", proto.Resolution{Allow: &yes}, "approved"},
			{"session", proto.Resolution{Allow: &yes, Always: true}, "approved_for_session"},
			{"deny", proto.Resolution{Allow: &no, Message: "Keep scope."}, map[string]any{"denied": map[string]any{"rejection": "Keep scope."}}},
			{"cancel", proto.Resolution{Cancel: true}, "abort"},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				_, hub, f, c, _ := codexRemoteAskFixture(t)
				params := map[string]any{"conversationId": remoteRaw, "callId": "legacy-call", "command": []string{"printf", "two words"}, "fileChanges": map[string]any{"/workspace/example.go": map[string]any{"type": "add"}}}
				ix, result := codexRemoteAskAnswer(t, hub, f, c, codexRemoteAskMessage(method, params), tc.res)
				wantTool := "Bash"
				if method == "applyPatchApproval" {
					wantTool = "Edit"
					if ix.Summary != "/workspace/example.go" {
						t.Fatalf("missing patch paths: %+v", ix)
					}
				} else if !strings.Contains(ix.Summary, "'two words'") {
					t.Fatalf("legacy argv was not quoted: %+v", ix)
				}
				if ix.Kind != proto.IxPermission || ix.ToolUseID != "legacy-call" || ix.ToolName != wantTool || !reflect.DeepEqual(result["decision"], tc.want) || f.count("turn/start") != 0 {
					t.Fatalf("legacy approval: interaction=%+v reply=%v", ix, result)
				}
			})
		}
	}
}

func TestCodexRemoteMCPElicitation(t *testing.T) {
	for _, mode := range []string{"form", "openai/form", "openaiForm", "url", "openai/userVerification"} {
		for _, action := range []string{"accept", "decline", "cancel"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				_, hub, f, c, _ := codexRemoteAskFixture(t)
				schema := map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}
				params := map[string]any{"threadId": remoteRaw, "serverName": "sample", "mode": mode, "message": "Confirm access.",
					"requestedSchema": schema, "url": "https://example.com/verify", "elicitationId": "verify-1"}
				res := proto.Resolution{Action: action, Content: map[string]any{"name": "Sample"}, Cancel: action == "cancel"}
				ix, result := codexRemoteAskAnswer(t, hub, f, c, codexRemoteAskMessage("mcpServer/elicitation/request", params), res)
				if ix.Kind != proto.IxElicitation || ix.MCPServerName != "sample" || !ix.CanCancel || ix.Elicitation == nil {
					t.Fatalf("elicitation card: %+v", ix)
				}
				e := ix.Elicitation
				var gotSchema map[string]any
				if json.Unmarshal(e.RequestedSchema, &gotSchema) != nil || !reflect.DeepEqual(gotSchema, schema) || e.Mode != mode || e.Message != "Confirm access." || e.URL != params["url"] || e.ID != "verify-1" {
					t.Fatalf("elicitation metadata changed: %+v", e)
				}
				var wantContent any
				if action == "accept" {
					wantContent = res.Content
				}
				if result["action"] != action || !reflect.DeepEqual(result["content"], wantContent) || result["_meta"] != nil {
					t.Fatalf("elicitation reply: %v", result)
				}
			})
		}
	}
}

func TestCodexRemoteRequestUserInputFields(t *testing.T) {
	yes := true
	choices := []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}, map[string]any{"label": "A, B"}}
	for _, tc := range []struct {
		name      string
		questions []any
		res       proto.Resolution
		answers   map[string]any
		fields    []proto.Field
		multi     bool
	}{
		{name: "multi-select options", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Options: []string{"A", "B"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"A", "B"}}}, multi: true},
		{name: "multi-select values", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Values: map[string]string{"choices": "B, A\nB"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"B", "A", "B"}}}, multi: true},
		{name: "comma in option label", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Answers: map[string]string{"Choose items": "A, B"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"A, B"}}}, multi: true},
		{name: "optional omitted", questions: []any{map[string]any{"id": "note", "question": "Optional note", "isOther": true}}, res: proto.Resolution{Allow: &yes}, answers: map[string]any{}, fields: []proto.Field{{Key: "note", Label: "Optional note", Optional: true}}},
		{name: "required and optional text", questions: []any{map[string]any{"id": "name", "question": "Name"}, map[string]any{"id": "note", "question": "Optional note", "isOther": true}}, res: proto.Resolution{Values: map[string]string{"name": "Sample"}}, answers: map[string]any{"name": map[string]any{"answers": []any{"Sample"}}}, fields: []proto.Field{{Key: "name", Label: "Name"}, {Key: "note", Label: "Optional note", Optional: true}}},
		{name: "secret", questions: []any{map[string]any{"id": "password", "question": "Password", "isSecret": true, "options": choices}}, res: proto.Resolution{Values: map[string]string{"password": "synthetic-password"}}, answers: map[string]any{"password": map[string]any{"answers": []any{"synthetic-password"}}}, fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}}},
		{name: "optional secret", questions: []any{map[string]any{"id": "password", "question": "Password", "isSecret": true, "isOther": true}}, res: proto.Resolution{Allow: &yes}, answers: map[string]any{}, fields: []proto.Field{{Key: "password", Label: "Password", Secret: true, Optional: true}}},
		{name: "cancel", questions: []any{map[string]any{"id": "name", "question": "Name"}}, res: proto.Resolution{Cancel: true}, answers: map[string]any{}, fields: []proto.Field{{Key: "name", Label: "Name"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			params := map[string]any{"threadId": remoteRaw, "questions": tc.questions}
			ix, result := codexRemoteAskAnswer(t, hub, f, c, codexRemoteAskMessage("item/tool/requestUserInput", params), tc.res)
			if ix.Kind != proto.IxQuestion || !ix.CanCancel || !reflect.DeepEqual(ix.Fields, tc.fields) || !reflect.DeepEqual(result["answers"], tc.answers) {
				t.Fatalf("question: interaction=%+v reply=%v", ix, result)
			}
			if tc.multi && (len(ix.Questions) != 1 || !ix.Questions[0].MultiSelect) {
				t.Fatalf("multi-select not preserved: %+v", ix)
			}
			if strings.Contains(tc.name, "secret") && len(ix.Questions) != 0 {
				t.Fatal("secret answer exposed as an ordinary question")
			}
		})
	}
}

func TestCodexRemoteAskRejectsNonUserAnswers(t *testing.T) {
	yes := true
	for _, res := range []proto.Resolution{
		{Allow: &yes, Dismiss: true}, {Allow: &yes, Remembered: true}, {Allow: &yes, Late: true}, {Allow: &yes, AnsweredBy: "terminal"}, {},
	} {
		t.Run(string(mustJSON(res)), func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return res }
			hub.mu.Unlock()
			c.request(codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "command": "go test ./..."}))
			waitFor(t, "unanswered request released", func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				return len(hub.interactions()) == 1 && len(c.asks) == 0
			})
			if f.replyCount() != 0 {
				t.Fatal("observer answered without an explicit user decision")
			}
		})
	}
}

func codexRemoteAskEvent(c *codexRemote, method string, params map[string]any) {
	params["threadId"] = remoteRaw
	data, _ := json.Marshal(params)
	c.message(codexMessage{Method: method, Params: data})
}

func codexRemotePendingPlan(t *testing.T, c *codexRemote, hub *fakeHub) {
	t.Helper()
	codexRemoteAskEvent(c, "turn/started", map[string]any{"turn": map[string]any{"id": "planning"}})
	item := map[string]any{"turnId": "planning", "item": map[string]any{"type": "plan", "id": "plan-1", "text": "1. Inspect the change.\n2. Run the checks."}}
	codexRemoteAskEvent(c, "item/completed", item)
	codexRemoteAskEvent(c, "item/completed", item)
	if len(hub.interactions()) != 0 {
		t.Fatal("plan was offered before its turn completed")
	}
	codexRemoteAskEvent(c, "turn/completed", map[string]any{"turn": map[string]any{"id": "planning", "status": "completed"}})
	waitFor(t, "plan confirmation card", func() bool { return len(hub.interactions()) == 1 })
}

func TestCodexRemotePlanConfirmation(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		res  proto.Resolution
	}{
		{"approve", proto.Resolution{Approve: &yes}},
		{"revise", proto.Resolution{Approve: &no, Feedback: "Make the change smaller."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			n.state.put(id, sessionState{AppMode: "plan", PlanThen: "default"})
			answers := make(chan proto.Resolution, 1)
			t.Cleanup(func() { close(answers) })
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return <-answers }
			hub.mu.Unlock()
			f.mu.Lock()
			f.response = func(method string, _ map[string]any) (any, bool) {
				if method == "thread/prepareApprovedPlan" {
					return map[string]any{"prompt": "Execute the approved plan."}, true
				}
				return nil, false
			}
			f.mu.Unlock()
			codexRemotePendingPlan(t, c, hub)
			ix := hub.interactions()[0]
			if ix.Kind != proto.IxPlan || ix.Agent != "codex" || ix.SessionID != id || ix.ToolUseID != "plan-1" || ix.Plan != "1. Inspect the change.\n2. Run the checks." || ix.PlanThen != "default" {
				t.Fatalf("plan card: %+v", ix)
			}
			if f.count("thread/prepareApprovedPlan") != 0 || f.count("turn/start") != 0 {
				t.Fatal("plan continued before approval")
			}
			answers <- tc.res
			waitFor(t, "plan continuation", func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				return f.count("turn/start") == 1 && !c.threads[remoteRaw].startingPersonaTurn
			})
			turn := f.sent("turn/start")[0]
			text := turn["input"].([]any)[0].(map[string]any)["text"].(string)
			if turn["threadId"] != remoteRaw || f.count("turn/steer") != 0 {
				t.Fatalf("plan continuation went to another turn: %v", turn)
			}
			if tc.name == "approve" {
				prepared := f.sent("thread/prepareApprovedPlan")
				wantMode := map[string]any{"mode": "default", "settings": map[string]any{"model": "example", "reasoning_effort": "high"}}
				if len(prepared) != 1 || prepared[0]["threadId"] != remoteRaw || prepared[0]["markdown"] != ix.Plan || text != "Execute the approved plan." || !reflect.DeepEqual(turn["collaborationMode"], wantMode) {
					t.Fatalf("approved plan: prepared=%v turn=%v", prepared, turn)
				}
			} else if f.count("thread/prepareApprovedPlan") != 0 || !strings.Contains(text, tc.res.Feedback) || turn["collaborationMode"] != nil {
				t.Fatalf("plan revision: %v", turn)
			}
			if len(hub.interactions()) != 1 {
				t.Fatal("duplicate plan item opened another confirmation")
			}
		})
	}
}

func TestCodexRemotePlanDismissedOnComputerActivity(t *testing.T) {
	for _, method := range []string{"turn/started", "item/started", "thread/closed"} {
		t.Run(method, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			answers := make(chan proto.Resolution, 1)
			t.Cleanup(func() { close(answers) })
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return <-answers }
			hub.mu.Unlock()
			codexRemotePendingPlan(t, c, hub)
			params := map[string]any{}
			if method == "turn/started" {
				params["turn"] = map[string]any{"id": "computer-turn"}
			} else if method == "item/started" {
				params["item"] = map[string]any{"type": "userMessage", "id": "computer-input"}
			}
			codexRemoteAskEvent(c, method, params)
			waitFor(t, "plan card withdrawn", func() bool { return !n.activeAsks.active(id) })
			c.mu.Lock()
			plan := c.threads[remoteRaw].plan
			c.mu.Unlock()
			if plan != nil {
				t.Fatal("computer activity retained the old plan")
			}
			yes := true
			answers <- proto.Resolution{Approve: &yes}
			if f.count("thread/prepareApprovedPlan") != 0 || f.count("turn/start") != 0 || f.count("turn/steer") != 0 {
				t.Fatal("late approval continued a plan already decided on the computer")
			}
		})
	}
}
