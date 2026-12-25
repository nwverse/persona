//go:build !node_shard || node_codex

package node

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/workspace/codehandoff"
	"github.com/nwverse/persona/server/internal/proto"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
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
			if tc.name == "execpolicy" {
				params["availableDecisions"] = []any{tc.want}
			}
			m := codexRemoteAskMessage("item/commandExecution/requestApproval", params)
			ix, result := codexRemoteAskAnswer(t, hub, f, c, m, tc.res)
			if ix.Kind != proto.IxPermission || ix.ToolName != "Bash" || ix.ToolUseID != "command" || !reflect.DeepEqual(result["decision"], tc.want) {
				t.Fatalf("approval: interaction=%+v reply=%v", ix, result)
			}
			wantLabel := "持久允许命令前缀（跨会话）：go test"
			if strings.HasPrefix(tc.name, "network") {
				wantLabel = "持久允许访问主机（跨会话）：example.com"
				if !strings.Contains(ix.Reason, "持久拒绝访问主机（跨会话）：example.com") {
					t.Fatalf("network denial scope missing: %q", ix.Reason)
				}
			}
			if ix.AlwaysLabel != wantLabel || !strings.Contains(ix.Reason, wantLabel) ||
				!strings.Contains(ix.Reason, "CODEX_HOME") || !strings.Contains(ix.Reason, c.spec.Home) {
				t.Fatalf("persistent scope missing: label=%q reason=%q", ix.AlwaysLabel, ix.Reason)
			}
			c.request(m)
			if len(hub.interactions()) != 1 || f.replyCount() != 1 || f.count("turn/start") != 0 {
				t.Fatal("approval was answered twice or cancellation sent feedback as a turn")
			}
		})
	}
}

func TestCodexRemoteMalformedAmendmentStaysSessionScoped(t *testing.T) {
	yes := true
	for _, prefix := range []any{[]string{}, []string{"", "test"}, "go test", []any{"go", 42}} {
		t.Run(string(mustJSON(prefix)), func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			params := map[string]any{"threadId": remoteRaw, "command": "go test", "reason": "Run the checks.",
				"proposedExecpolicyAmendment": prefix, "proposedNetworkPolicyAmendments": []any{
					map[string]any{"action": "allow", "host": "https://example.com/path"},
					map[string]any{"action": "allow", "host": ""},
					map[string]any{"action": "other", "host": "example.com"},
				}}
			ix, reply := codexRemoteAskAnswer(t, hub, f, c, codexRemoteAskMessage("item/commandExecution/requestApproval", params), proto.Resolution{Allow: &yes, Always: true})
			if reply["decision"] != "acceptForSession" || ix.AlwaysLabel != "本会话不再问这个命令" || ix.Reason != "Run the checks." {
				t.Fatalf("session approval: label=%q reason=%q reply=%v", ix.AlwaysLabel, ix.Reason, reply)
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
	for _, mode := range []string{"form", "openai/form", "openaiForm", "url"} {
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
				wantMode := "form"
				if mode == "url" {
					wantMode = "url"
				}
				if json.Unmarshal(e.RequestedSchema, &gotSchema) != nil || !reflect.DeepEqual(gotSchema, schema) || e.Mode != wantMode || e.Message != "Confirm access." || e.URL != params["url"] || e.ID != "verify-1" {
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

func TestCodexRemoteUnsupportedMCPElicitation(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`)
	for _, tc := range []struct{ mode, schema string }{
		{"openai/userVerification", string(schema)}, {"unknown", string(schema)}, {"form", "{}"}, {"openai/form", "null"},
		{"openaiForm", `{"type":"array","properties":{"name":{"type":"string"}}}`},
		{"form", `{"type":"object","properties":{"name":null}}`},
		{"form", `{"type":"object","properties":{}}`},
	} {
		_, hub, f, c, _ := codexRemoteAskFixture(t)
		m := codexRemoteAskMessage("mcpServer/elicitation/request", map[string]any{"threadId": remoteRaw, "mode": tc.mode, "requestedSchema": json.RawMessage(tc.schema)})
		c.request(m)
		c.mu.Lock()
		asks := len(c.asks)
		c.mu.Unlock()
		if asks != 0 || len(hub.interactions()) != 0 || f.replyCount() != 0 {
			t.Fatalf("unsupported elicitation %q %s published a card or replied", tc.mode, tc.schema)
		}
	}
}

func TestCodexRemoteRequestUserInputFields(t *testing.T) {
	yes := true
	choices := []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}, map[string]any{"label": "A, B"}}
	for _, tc := range []struct {
		name      string
		kind      string
		questions []any
		res       proto.Resolution
		answers   map[string]any
		fields    []proto.Field
		multi     bool
	}{
		{name: "multi-select options", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Options: []string{"A", "B"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"A", "B"}}}, multi: true},
		{name: "multi-select values", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Values: map[string]string{"choices": "B, A\nB"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"B", "A", "B"}}}, multi: true},
		{name: "comma in option label", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Answers: map[string]string{"Choose items": "A, B"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"A, B"}}}, multi: true},
		{name: "optional omitted", kind: proto.IxElicitation, questions: []any{map[string]any{"id": "note", "question": "Optional note", "isOther": true}}, res: proto.Resolution{Action: "accept"}, answers: map[string]any{}},
		{name: "required and optional text", kind: proto.IxElicitation, questions: []any{map[string]any{"id": "name", "question": "Name"}, map[string]any{"id": "note", "question": "Optional note", "isOther": true}}, res: proto.Resolution{Action: "accept", Content: map[string]any{"name": "Sample"}}, answers: map[string]any{"name": map[string]any{"answers": []any{"Sample"}}}},
		{name: "secret", kind: proto.IxPermission, questions: []any{map[string]any{"id": "password", "question": "Password", "isSecret": true}}, res: proto.Resolution{Allow: &yes, Values: map[string]string{"password": "synthetic-password"}}, answers: map[string]any{"password": map[string]any{"answers": []any{"synthetic-password"}}}, fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}}},
		{name: "optional secret ignores ordinary answers", kind: proto.IxPermission, questions: []any{map[string]any{"id": "password", "question": "Password", "isSecret": true, "isOther": true}}, res: proto.Resolution{Allow: &yes, Answers: map[string]string{"password": "ignored", "Password": "also ignored"}}, answers: map[string]any{}, fields: []proto.Field{{Key: "password", Label: "Password", Secret: true, Optional: true}}},
		{name: "cancel", kind: proto.IxElicitation, questions: []any{map[string]any{"id": "name", "question": "Name"}}, res: proto.Resolution{Action: "cancel"}, answers: map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			params := map[string]any{"threadId": remoteRaw, "questions": tc.questions}
			ix, result := codexRemoteAskAnswer(t, hub, f, c, codexRemoteAskMessage("item/tool/requestUserInput", params), tc.res)
			kind := firstNonEmpty(tc.kind, proto.IxQuestion)
			if ix.Kind != kind || ix.CanCancel != (kind != proto.IxPermission) || !reflect.DeepEqual(ix.Fields, tc.fields) || !reflect.DeepEqual(result["answers"], tc.answers) {
				t.Fatalf("question: interaction=%+v reply=%v", ix, result)
			}
			if kind == proto.IxElicitation && (ix.Elicitation == nil || ix.Elicitation.Mode != "form" ||
				!codexElicitationObject(ix.Elicitation.RequestedSchema)) {
				t.Fatalf("missing text form: %+v", ix.Elicitation)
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

func TestCodexRemoteMixedSecretAndChoicesStayInTerminal(t *testing.T) {
	_, hub, f, c, _ := codexRemoteAskFixture(t)
	c.request(codexRemoteAskMessage("item/tool/requestUserInput", map[string]any{"threadId": remoteRaw, "questions": []any{
		map[string]any{"id": "code", "question": "Code", "isSecret": true, "options": []any{map[string]any{"label": "A"}}},
	}}))
	c.request(codexRemoteAskMessage("item/tool/requestUserInput", map[string]any{"threadId": remoteRaw, "questions": []any{
		map[string]any{"id": "code", "question": "Code", "isSecret": true},
		map[string]any{"id": "choice", "question": "Choose one", "options": []any{map[string]any{"label": "A"}}},
	}}))
	c.mu.Lock()
	asks := len(c.asks)
	c.mu.Unlock()
	if asks != 0 || len(hub.interactions()) != 0 || f.replyCount() != 0 {
		t.Fatal("a mixed request published a card or replied")
	}
}

func TestCodexRemoteAskRejectsNonUserAnswers(t *testing.T) {
	yes := true
	for _, res := range []proto.Resolution{
		{Allow: &yes, Dismiss: true}, {Allow: &yes, Remembered: true}, {Allow: &yes, Late: true}, {Allow: &yes, AnsweredBy: "terminal"}, {}, {Allow: &yes, Always: true},
	} {
		t.Run(string(mustJSON(res)), func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return res }
			hub.mu.Unlock()
			c.request(codexRemoteAskMessage("item/commandExecution/requestApproval", map[string]any{"threadId": remoteRaw, "command": "go test ./...",
				"availableDecisions": []string{"accept"}, "proposedExecpolicyAmendment": []string{"go", "test"}}))
			waitFor(t, "unanswered request released", func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				return len(hub.interactions()) == 1 && len(c.asks) == 0
			})
			if f.replyCount() != 0 || hub.interactions()[0].AlwaysLabel != "" {
				t.Fatal("observer replied to an invalid answer or offered an unsupported decision")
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

func codexRemotePlanRead(status, latest string) map[string]any {
	turns := []map[string]string{{"id": "planning", "status": "completed"}}
	if latest != "planning" {
		turns = append(turns, map[string]string{"id": latest, "status": "completed"})
	}
	return map[string]any{"thread": map[string]any{"id": remoteRaw, "status": map[string]string{"type": status}, "turns": turns}}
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
			f.response = func(method string, p map[string]any) (any, bool) {
				if method == "thread/read" && p["includeTurns"] == true {
					return codexRemotePlanRead("idle", "planning"), true
				}
				if method == "thread/prepareApprovedPlan" {
					return map[string]any{"prompt": "Execute the approved plan."}, true
				}
				return nil, false
			}
			f.mu.Unlock()
			codexRemotePendingPlan(t, c, hub)
			ix := hub.interactions()[0]
			if ix.Kind != proto.IxPlan || ix.ToolName != "ExitPlanMode" || ix.Agent != "codex" || ix.SessionID != id || ix.ToolUseID != "plan-1" || ix.Plan != "1. Inspect the change.\n2. Run the checks." || ix.PlanThen != "default" {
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
				st, _ := n.state.get(id)
				if len(prepared) != 1 || prepared[0]["threadId"] != remoteRaw || prepared[0]["markdown"] != ix.Plan || text != "Execute the approved plan." ||
					!reflect.DeepEqual(turn["collaborationMode"], wantMode) || st.AppMode != "default" || turn["approvalPolicy"] != "on-request" {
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
	for _, method := range []string{"turn/started", "item/started", "thread/closed", "thread/archived", "thread/reverted"} {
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
			waitFor(t, "plan card withdrawn", func() bool { return !n.activeAsks.Active(id) })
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

func TestCodexRemotePlanRechecksDaemonBeforeContinuation(t *testing.T) {
	for _, tc := range []struct {
		name, status, latest string
		wantPrepare          int
		freshThread          bool
	}{
		{"unloaded", "notLoaded", "planning", 0, false},
		{"active", "active", "planning", 0, false},
		{"newer completed turn", "idle", "newer", 0, false},
		{"newer turn after prepare", "idle", "newer", 1, false},
		{"fresh thread does not preempt verification", "idle", "newer", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hub, f, c, _ := codexRemoteAskFixture(t)
			yes := true
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Approve: &yes} }
			hub.mu.Unlock()
			read := make(chan struct{}, 2)
			f.mu.Lock()
			f.response = func(method string, p map[string]any) (any, bool) {
				switch {
				case method == "thread/read" && p["includeTurns"] == true:
					read <- struct{}{}
					if tc.freshThread {
						cwd := threadOf(c, remoteRaw).cwd
						codexRemoteAskEvent(c, "thread/started", map[string]any{"thread": map[string]string{"id": remoteOther, "cwd": cwd}})
					}
					if tc.wantPrepare == 1 && f.count("thread/prepareApprovedPlan") == 0 {
						return codexRemotePlanRead("idle", "planning"), true
					}
					return codexRemotePlanRead(tc.status, tc.latest), true
				case method == "thread/prepareApprovedPlan":
					return map[string]any{"prompt": "Implement the plan."}, true
				}
				return nil, false
			}
			f.mu.Unlock()
			codexRemotePendingPlan(t, c, hub)
			waitFor(t, "plan history checked", func() bool { return len(read) == 1+tc.wantPrepare })
			waitFor(t, "plan decision finished", func() bool { return threadOf(c, remoteRaw).plan == nil })
			if f.count("thread/prepareApprovedPlan") != tc.wantPrepare || f.count("turn/start") != 0 || f.count("turn/steer") != 0 {
				t.Fatal("stale plan executed")
			}
		})
	}
}

func TestCodexRemotePlanFallback(t *testing.T) {
	for _, tc := range []struct {
		name, recorded, mode, approval, sandbox string
		prepareError, turnError                 int
		paginated                               bool
	}{
		{name: "older daemon", mode: "default", prepareError: -32601},
		{name: "invalid recorded mode", recorded: "plan", mode: "default", prepareError: -32601},
		{name: "recorded edits", recorded: "acceptEdits", mode: "acceptEdits", approval: "untrusted", sandbox: "workspaceWrite", prepareError: -32601},
		{name: "recorded bypass", recorded: proto.ModeBypass, mode: proto.ModeBypass, approval: "never", sandbox: "dangerFullAccess"},
		{name: "paginated history", mode: "default", paginated: true},
		{name: "explicit prepare rejection", mode: "default", prepareError: -32602},
		{name: "fallback rejected", mode: "default", prepareError: -32601, turnError: -32602},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, f, c, id := codexRemoteAskFixture(t)
			n.state.put(id, sessionState{PlanThen: tc.recorded})
			yes := true
			hub.mu.Lock()
			hub.answer = func(proto.Interaction) proto.Resolution {
				// The recorded mode on the card wins over a conflicting client answer.
				return proto.Resolution{Approve: &yes, Mode: "auto"}
			}
			hub.mu.Unlock()
			f.mu.Lock()
			f.response = func(method string, p map[string]any) (any, bool) {
				switch {
				case method == "thread/read" && p["includeTurns"] == true:
					if tc.paginated {
						return map[string]any{"thread": map[string]any{"id": remoteRaw, "historyMode": "paginated", "status": map[string]string{"type": "idle"}}}, true
					}
					return codexRemotePlanRead("idle", "planning"), true
				case method == "thread/turns/list":
					return map[string]any{"data": []map[string]string{{"id": "planning", "status": "completed"}}}, true
				case method == "thread/prepareApprovedPlan":
					if tc.prepareError != 0 {
						return &codexError{Code: tc.prepareError, Message: "prepare rejected"}, true
					}
					return map[string]any{"prompt": "Execute the approved plan."}, true
				case method == "turn/start" && tc.turnError != 0:
					return &codexError{Code: tc.turnError, Message: "continuation rejected"}, true
				}
				return nil, false
			}
			f.mu.Unlock()
			codexRemotePendingPlan(t, c, hub)
			if got := hub.interactions()[0].PlanThen; got != tc.mode {
				t.Fatalf("plan following mode = %q, want %q", got, tc.mode)
			}
			wantError := ""
			if tc.turnError != 0 {
				wantError = "continuation rejected"
			}
			waitFor(t, "plan decision outcome", func() bool {
				current := threadOf(c, remoteRaw)
				if wantError != "" {
					return strings.Contains(current.failure, wantError)
				}
				return current.turn == "turn-1" && !current.startingPersonaTurn
			})
			turns := f.sent("turn/start")
			if len(turns) != 1 || f.count("turn/steer") != 0 {
				t.Fatalf("plan continuation turns: %v", turns)
			}
			turn := turns[0]
			wantText := "Execute the approved plan."
			if tc.prepareError != 0 {
				wantText = "Implement the plan."
			}
			text := turn["input"].([]any)[0].(map[string]any)["text"]
			mode := turn["collaborationMode"].(map[string]any)
			approval, _ := turn["approvalPolicy"].(string)
			sandbox, _ := turn["sandboxPolicy"].(map[string]any)
			if turn["threadId"] != remoteRaw || text != wantText || mode["mode"] != "default" || approval != tc.approval ||
				tc.sandbox != "" && sandbox["type"] != tc.sandbox || tc.sandbox == "" && sandbox != nil {
				t.Fatalf("plan continuation settings: %v", turn)
			}
			if tc.paginated && f.count("thread/turns/list") != 2 {
				t.Fatal("paginated history was not checked before preparing and continuing the plan")
			}
		})
	}
}

func TestCodexRemotePlanExitOmitsReasoningEffortForNoEffortModel(t *testing.T) {
	n, hub, f, c, id := codexRemoteAskFixture(t)
	f.mu.Lock()
	f.models = map[string]any{"data": []any{
		map[string]any{"id": "gpt-5", "model": "gpt-5", "defaultReasoningEffort": "high", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "high"}}},
		map[string]any{"id": "no-effort-model", "model": "no-effort-model", "supportedReasoningEfforts": []any{}},
	}}
	f.threadModel = "gpt-5"
	f.threadEffort = "high"
	f.reject, f.rejectCode = "thread/settings/update", -32601
	f.response = func(method string, p map[string]any) (any, bool) {
		switch {
		case method == "thread/read" && p["includeTurns"] == true:
			return codexRemotePlanRead("idle", "planning"), true
		case method == "thread/prepareApprovedPlan":
			return map[string]any{"prompt": "Execute the approved plan."}, true
		}
		return nil, false
	}
	f.mu.Unlock()
	c.loadModels()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := n.setModelAndModes(t.Context(), id, "no-effort-model", "", "", false, nil); err != nil {
		t.Fatal(err)
	}
	yes := true
	hub.mu.Lock()
	hub.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Approve: &yes} }
	hub.mu.Unlock()

	codexRemotePendingPlan(t, c, hub)
	waitFor(t, "plan continuation started", func() bool {
		cur := threadOf(c, remoteRaw)
		return cur.turn == "turn-1" && !cur.startingPersonaTurn
	})
	turns := f.sent("turn/start")
	if len(turns) != 1 {
		t.Fatalf("plan continuation turns = %v", turns)
	}
	turn := turns[0]
	mode, _ := turn["collaborationMode"].(map[string]any)
	settings, _ := mode["settings"].(map[string]any)
	if turn["model"] != "no-effort-model" || settings["model"] != "no-effort-model" {
		t.Fatalf("plan continuation model = %v (settings=%v)", turn["model"], settings)
	}
	if _, hasEffort := settings["reasoning_effort"]; hasEffort {
		t.Fatalf("plan continuation attached stale reasoning_effort for no-effort model: %v", settings)
	}
}

// What a session in a lent copy may still get (docs/server/code-handoff.md).

// lentNode is a node with an open copy and the record of one session in it; end is when the handoff ends.
func lentNode(t *testing.T, session string, end time.Time) (n *Node, tree string) {
	t.Helper()
	n, _ = runtimeNode(t)
	return n, lend(t, n, session, end)
}

func lend(t *testing.T, n *Node, session string, end time.Time) (tree string) {
	t.Helper()
	const id = "ho_0123456789abcdef01234567"
	tree = filepath.Join(n.dir, codehandoff.DirName, "work", id, "tree")
	records := filepath.Join(n.dir, codehandoff.DirName, "records")
	raw, err := json.Marshal(map[string]any{"side": "work", "phase": wire.CodeHandoffActive, "tree": "tree", "sessions": []string{session},
		"grant": wire.CodeHandoffGrant{ID: id, TodoID: "todo_1", SourceID: "a", TargetID: "b", Access: wire.CodeHandoffEdit, ExpiresAt: end, MaxBytes: 1 << 20}})
	if err := errors.Join(err, os.MkdirAll(tree, 0o700), os.MkdirAll(records, 0o700), os.WriteFile(filepath.Join(records, "work-"+id+".json"), raw, 0o600)); err != nil {
		t.Fatal(err)
	}
	return tree
}

func refusedWith(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestAnExpiredCopyTakesNoSessionCall(t *testing.T) {
	n, tree := lentNode(t, "s1", time.Now().Add(-time.Second))
	n.agents["s1"] = host.Agent{PaneID: "w1:p1", Cwd: tree}
	params := json.RawMessage(`{"session_id":"s1","text":"go on","id":"card"}`)
	for _, m := range []string{"codex.answer", "codex.owner_answer", "session.queue.send_now", "session.queue.edit", "session.rewind", "session.send",
		"session.keys", "session.modes", "session.rename", "session.switch", "session.codex.takeover.commit", "session.claude.takeover.commit", "start.continue"} {
		if _, err := n.handleMethod(t.Context(), m, params); refusedWith(err) != wire.CodeHandoffExpired {
			t.Errorf("%s got %v", m, err)
		}
	}
	// What was let through before and waited, and what is not a call.
	if err := n.sendLocked(t.Context(), "s1", "go on", nil, sendOpts{}); refusedWith(err) != wire.CodeHandoffExpired {
		t.Errorf("a message that waited got %v", err)
	}
	if n.answerReaches(proto.Interaction{SessionID: "s1"}) || n.answerReaches(proto.Interaction{Cwd: tree}) {
		t.Error("a late answer to a card goes in")
	}
	if !n.answerReaches(proto.Interaction{SessionID: "s2", Cwd: n.home}) {
		t.Error("an answer to a session elsewhere is dropped")
	}
}

// The owner's yes to a card that was open when the copy closed allows nothing.
func TestALateYesAllowsNothing(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, hub := runtimeNode(t)
		tree, yes := lend(t, n, "s1", time.Now().Add(end)), true
		hub.mu.Lock()
		hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }
		hub.mu.Unlock()
		now := time.Now()
		res, ok, err := n.ask(t.Context(), proto.Interaction{ID: "ix_1", SessionID: "s1", Cwd: tree, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Minute)})
		if open := name == "open"; err != nil || ok != open || (res.Allow != nil) != open {
			t.Errorf("%s: %+v, %v, %v", name, res, ok, err)
		}
	}
}

type typedControl struct {
	fakeTermControl
	got string
}

func (c *typedControl) Input(text string) error { c.got += text; return nil }

func TestKeysTypedInAWatchedTerminalStopAtTheEnd(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, tree := lentNode(t, "s1", time.Now().Add(end))
		n.agents["s1"] = host.Agent{PaneID: "w1:p1", Cwd: tree}
		c := &typedControl{fakeTermControl: fakeTermControl{done: make(chan struct{})}}
		s := newTestStream(func() {}, nil)
		s.SetControl(c)
		n.setTermStream("s1", s)
		n.onTerminalEvent("terminal.input", json.RawMessage(`{"session_id":"s1","text":"ls"}`))
		if got := c.got; (got == "ls") != (name == "open") {
			t.Errorf("%s: the terminal got %q", name, got)
		}
	}
}

// A Codex that waited for its first message is written to under the id it had, while its handoff lasts and no longer;
// the earlier id of another Codex opens nothing.
func TestAWaitingCodexKeepsItsEarlierID(t *testing.T) {
	wait, other := codexWaitID(), codexWaitID()
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, tree := lentNode(t, wait, time.Now().Add(end))
		n.agents["thread"], n.agents["outside"] = host.Agent{PaneID: "w1:p1", Cwd: tree}, host.Agent{PaneID: "w1:p2", Cwd: n.home}
		n.codexAttached = map[string]codexAttach{wait: {thread: "thread", at: time.Now()}, other: {thread: "outside", at: time.Now()}}
		send := func(id string) string {
			_, _, _, err := n.codeHandoffs().Admit(t.Context(), "session.send", json.RawMessage(`{"session_id":"`+id+`"}`))
			return refusedWith(err)
		}
		want := map[string]string{"open": "", "expired": wire.CodeHandoffExpired}[name]
		if got := send(wait); got != want {
			t.Errorf("%s: under the earlier id %q, want %q", name, got, want)
		}
		if got := send(other); got != "" {
			t.Errorf("%s: a Codex outside is held: %q", name, got)
		}
		if name == "open" { // the earlier id now leads out of the copy: it must not count as the one session that runs
			n.codexAttached[wait] = codexAttach{thread: "outside", at: time.Now()}
			delete(n.agents, "outside")
			if got := send(wait); got != wire.CodeHandoffDenied {
				t.Errorf("an id that leads to another session got %q", got)
			}
		}
	}
}

// Everything typed into a pane goes through three functions, whatever timer, queue or repeat asked for it.
func TestNothingIsTypedIntoAClosedCopy(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, tree := lentNode(t, "s1", time.Now().Add(end))
		n.agents["s1"] = host.Agent{PaneID: "w1:p1", Cwd: tree}
		n.layouts = map[string]layout{host.Herdr: {panes: []host.Agent{{PaneID: "w1:p2", Cwd: tree}, {PaneID: "w1:p3", Cwd: n.home}}}}
		want := map[string]string{"open": "", "expired": wire.CodeHandoffExpired}[name]
		for _, pane := range []string{"w1:p1", "w1:p2", "w1:p3"} { // the Agent's, a shell left in the copy, one elsewhere
			want := map[bool]string{true: "", false: want}[pane == "w1:p3"]
			for what, err := range map[string]error{
				"prompt": n.hostPrompt(t.Context(), pane, "go on"), "text": n.sendText(t.Context(), pane, "go on"),
				"enter": n.sendKeys(t.Context(), pane, "enter"), "a choice": n.sendKeys(t.Context(), pane, "esc", "2"),
			} {
				if got := refusedWith(err); got != want {
					t.Errorf("%s: %s into %s got %v, want %q", name, what, pane, err, want)
				}
			}
			if err := deliveryRefusal(n.hostPrompt(t.Context(), pane, "go on")); want != "" && refusedWith(err) != want {
				t.Errorf("%s: the sender is told %v, as if it might have gone in", name, err)
			}
			if err := n.sendKeys(t.Context(), pane, "ctrl+c"); refusedWith(err) != "" {
				t.Errorf("%s: the Agent in %s cannot be ended: %v", name, pane, err)
			}
		}
	}
}

func TestACodexInAClosedCopyGetsNoTurn(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, hub, f, c, id := codexRemoteAskFixture(t)
		lend(t, n, id, time.Now().Add(end))
		open, yes, now := name == "open", true, time.Now()
		if err := n.sendCodex(t.Context(), id, "go on", nil); (err == nil) != open || (f.count("turn/start") == 1) != open {
			t.Errorf("%s: %v, %d turns", name, err, f.count("turn/start"))
		}
		hub.mu.Lock()
		hub.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }
		hub.mu.Unlock()
		if _, ok := c.askRemote(t.Context(), proto.Interaction{ID: "ix_1", SessionID: id, Kind: proto.IxPermission, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}, ""); ok != open {
			t.Errorf("%s: the owner's yes counted: %v", name, ok)
		}
	}
}

func TestAnApprovedPlanStaysWithinTheGrant(t *testing.T) {
	n, tree := lentNode(t, "s1", time.Now().Add(time.Hour))
	for mode, want := range map[string]string{"bypassPermissions": "default", "auto": "default", "dontAsk": "default", "": "default", "acceptEdits": "acceptEdits"} {
		for _, ix := range []proto.Interaction{{SessionID: "s1"}, {SessionID: "unknown", Cwd: tree}} {
			if got := n.planAfter(ix, proto.Resolution{Mode: mode}, ix.SessionID); got != want {
				t.Errorf("a plan approved with %q goes on in %q, want %q", mode, got, want)
			}
		}
		n.state.put("reader", sessionState{DispatchReadonly: true})
		if got := n.planAfter(proto.Interaction{Cwd: tree}, proto.Resolution{Mode: mode}, "reader"); got != "default" {
			t.Errorf("a session the hooks hold read-only goes on in %q", got)
		}
		if got := n.planAfter(proto.Interaction{}, proto.Resolution{Mode: "auto"}, "s2"); got != "auto" {
			t.Errorf("a plan elsewhere goes on in %q", got)
		}
	}
}

func TestALookAskedForDuringAnotherIsNotLost(t *testing.T) {
	n, _ := lentNode(t, "s1", time.Now().Add(-time.Second))
	var sweeps atomic.Int32
	for range 3 {
		n.sweepCodeHandoffs(t.Context(), &sweeps)
	}
	waitFor(t, "the looks to end", func() bool { return sweeps.Load() == 0 })
}

func TestNoPreviewServerInACopy(t *testing.T) {
	n, tree := lentNode(t, "s1", time.Now().Add(time.Hour))
	if _, _, err := n.previewTerminal(t.Context(), "", "w1", tree, "web"); refusedWith(err) != wire.CodeHandoffDenied {
		t.Errorf("a preview server in a copy got %v", err)
	}
	if _, _, err := n.previewTerminal(t.Context(), "", "w1", n.home, "web"); refusedWith(err) == wire.CodeHandoffDenied {
		t.Error("a preview server elsewhere is refused")
	}
}

// A tool's answer that comes after the handoff ended is not handed to its Agent; one that took its work back gets it.
func TestALateToolAnswerIsKept(t *testing.T) {
	for name, tc := range map[string]struct {
		end         time.Duration
		phase, tool string
		given       bool
	}{
		"open": {time.Hour, string(wire.CodeHandoffActive), "kb_search", true}, "expired": {-time.Second, string(wire.CodeHandoffActive), "kb_search", false},
		"returned": {time.Hour, string(wire.CodeHandoffFrozen), "kb_search", true}, "deleted": {-time.Second, string(wire.CodeHandoffPurgedNow), "kb_search", true},
		"its own": {-time.Second, string(wire.CodeHandoffActive), "code_handoff", true},
	} {
		n, hub := runtimeNode(t)
		lend(t, n, "s1", time.Now().Add(tc.end))
		records := filepath.Join(n.dir, codehandoff.DirName, "records", "work-ho_0123456789abcdef01234567.json")
		raw, err := os.ReadFile(records)
		raw = []byte(strings.Replace(string(raw), `"phase":"`+string(wire.CodeHandoffActive)+`"`, `"phase":"`+tc.phase+`"`, 1))
		if err := errors.Join(err, os.WriteFile(records, raw, 0o600)); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
			return proto.TextResult("the answer", false), nil, method == "mcp.call"
		}
		hub.mu.Unlock()
		dir, err := os.MkdirTemp("/tmp", "ch")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		ln, err := net.Listen("unix", filepath.Join(dir, "s"))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			if conn, err := ln.Accept(); err == nil {
				n.serveSock(t.Context(), conn)
			}
		}()
		conn, err := net.Dial("unix", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Write([]byte(`{"kind":"mcp.call","session_id":"s1","name":"` + tc.tool + `","args":{}}` + "\n")); err != nil {
			t.Fatal(err)
		}
		reply, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || strings.Contains(reply, "the answer\"") != tc.given {
			t.Errorf("%s: %q, %v", name, reply, err)
		}
	}
}
