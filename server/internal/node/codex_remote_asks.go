package node

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type codexRemoteRequest struct {
	codexRequest
	ConversationID    string                     `json:"conversationId"`
	CallID            string                     `json:"callId"`
	Command           json.RawMessage            `json:"command"`
	FileChanges       map[string]json.RawMessage `json:"fileChanges"`
	ExecAmendment     []string                   `json:"proposedExecpolicyAmendment"`
	NetworkAmendments []struct {
		Action string `json:"action"`
		Host   string `json:"host"`
	} `json:"proposedNetworkPolicyAmendments"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
	Title           string          `json:"title"`
	Description     string          `json:"description"`
	URL             string          `json:"url"`
	ElicitationID   string          `json:"elicitationId"`
	Questions       []struct {
		proto.Question
		ID          string `json:"id"`
		IsOther     bool   `json:"isOther"`
		IsSecret    bool   `json:"isSecret"`
		MultiSelect bool   `json:"multiSelect"`
	} `json:"questions"`
}

func (r codexRemoteRequest) approval(res proto.Resolution, legacy bool) any {
	accept, always, cancel := "accept", "acceptForSession", "cancel"
	execKey, execField, networkKey := "acceptWithExecpolicyAmendment", "execpolicy_amendment", "applyNetworkPolicyAmendment"
	var decline any = "decline"
	if legacy {
		accept, always, cancel = "approved", "approved_for_session", "abort"
		execKey, execField, networkKey = "approved_execpolicy_amendment", "proposed_execpolicy_amendment", "network_policy_amendment"
		decline = map[string]any{"denied": map[string]string{"rejection": res.Message}}
	}
	switch {
	case res.Cancel || (res.Action == "cancel" && res.Allow != nil && !*res.Allow):
		return cancel
	case res.Allow == nil:
		return nil
	}
	if res.Always {
		action := "deny"
		if *res.Allow {
			action = "allow"
		}
		for _, amendment := range r.NetworkAmendments {
			if amendment.Action == action && amendment.Host != "" {
				return map[string]any{networkKey: map[string]any{"network_policy_amendment": amendment}}
			}
		}
		if *res.Allow && len(r.ExecAmendment) > 0 {
			return map[string]any{execKey: map[string][]string{execField: r.ExecAmendment}}
		}
		accept = always
	}
	if *res.Allow {
		return accept
	}
	return decline
}

// Shared-server observers never auto-answer, including errors, declines, timeouts and unsupported requests.
func (c *codexRemote) request(m codexMessage) {
	var r codexRemoteRequest
	if json.Unmarshal(m.Params, &r) != nil {
		return
	}
	r.ThreadID, r.ItemID = firstNonEmpty(r.ThreadID, r.ConversationID), firstNonEmpty(r.ItemID, r.CallID)
	key := codexRequestKey(m.ID)
	if key == "" {
		return
	}
	c.mu.Lock()
	t, ok := c.threads[r.ThreadID]
	if !c.ready || !ok || !t.joined || c.finished[key] || c.asks[key] != nil {
		c.mu.Unlock()
		return
	}
	paths := append([]string(nil), t.files[r.ItemID]...)
	c.mu.Unlock()
	c.n.mu.Lock()
	machineID := c.n.machineID
	c.n.mu.Unlock()
	ix := proto.Interaction{ID: remoteInteractionID(machineID, c.spec.ID, c.generation, r.ThreadID, m.ID), SessionID: t.publicID, Cwd: firstNonEmpty(r.Cwd, t.cwd), SessionTitle: t.title, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolUseID: r.ItemID,
		Agent: "codex", Reason: strings.TrimSpace(r.Reason)}
	if c.n.sessionBlocked(ix.SessionID, ix.Cwd) {
		return // a blocked Agent folder (agentdirs.go): no card; an observer never answers, Codex's own client decides
	}
	var response func(proto.Resolution) (any, bool)
	switch m.Method {
	case "item/commandExecution/requestApproval", "execCommandApproval", "item/fileChange/requestApproval", "applyPatchApproval":
		ix.Kind = proto.IxPermission
		legacy := m.Method == "execCommandApproval" || m.Method == "applyPatchApproval"
		if m.Method == "item/commandExecution/requestApproval" || m.Method == "execCommandApproval" {
			var command string
			if json.Unmarshal(r.Command, &command) != nil && len(r.Command) > 0 {
				var argv []string
				if json.Unmarshal(r.Command, &argv) != nil {
					return
				}
				for i, arg := range argv {
					argv[i] = shellQuote(arg)
				}
				command = strings.Join(argv, " ")
			}
			ix.ToolName, ix.AlwaysLabel, ix.Summary = "Bash", "本会话不再问这个命令", unwrapShell(command)
			if len(r.ExecAmendment) > 0 || len(r.NetworkAmendments) > 0 {
				ix.AlwaysLabel = i18n.T(i18n.Default, "hub-computer.lcu_always")
			}
			ix.ToolInput, _ = json.Marshal(map[string]any{"command": ix.Summary})
		} else {
			paths = append(paths, slices.Sorted(maps.Keys(r.FileChanges))...)
			if r.GrantRoot != "" {
				paths = append(paths, r.GrantRoot)
			}
			ix.ToolName, ix.AlwaysLabel = "Edit", "本会话不再问这些文件"
			ix.Summary = firstNonEmpty(strings.Join(paths, "\n"), "修改文件")
			ix.ToolInput, _ = json.Marshal(map[string]any{"file_path": firstNonEmpty(paths...)})
			r.ExecAmendment, r.NetworkAmendments = nil, nil
		}
		response = func(res proto.Resolution) (any, bool) {
			decision := r.approval(res, legacy)
			return map[string]any{"decision": decision}, decision != nil
		}
	case "item/permissions/requestApproval":
		ix.Kind, ix.ToolName, ix.Summary, ix.ToolInput = proto.IxPermission, "权限", "Codex 要更多权限："+compactJSON(r.Permissions), r.Permissions
		ix.AlwaysLabel = "本会话都给这些权限"
		response = func(res proto.Resolution) (any, bool) {
			if res.Cancel || res.Allow == nil {
				return nil, false
			}
			var p map[string]any
			scope := "turn"
			if *res.Allow {
				_ = json.Unmarshal(r.Permissions, &p)
				maps.DeleteFunc(p, func(_ string, v any) bool { return v == nil })
				if res.Always {
					scope = "session"
				}
			}
			if p == nil {
				p = map[string]any{}
			}
			return map[string]any{"permissions": p, "scope": scope}, true
		}
	case "item/tool/requestUserInput":
		ix.Kind, ix.ToolName, ix.CanCancel = proto.IxQuestion, "request_user_input", true
		for _, q := range r.Questions {
			if q.IsSecret || len(q.Options) == 0 {
				ix.Fields = append(ix.Fields, proto.Field{Key: q.ID, Label: q.Question.Question, Secret: q.IsSecret, Optional: q.IsOther})
			}
			// Preserve the chat clients' text prompt for required, non-secret answers.
			if !q.IsSecret && (len(q.Options) > 0 || !q.IsOther) {
				q.Question.MultiSelect = q.MultiSelect || q.Question.MultiSelect
				ix.Questions = append(ix.Questions, q.Question)
			}
		}
		response = func(res proto.Resolution) (any, bool) {
			answers := map[string]any{}
			if res.Cancel {
				return map[string]any{"answers": answers}, true
			}
			for _, q := range r.Questions {
				a := firstNonEmpty(res.Values[q.ID], res.Answers[q.ID], res.Answers[q.Question.Question])
				values := []string{a}
				switch {
				case len(r.Questions) == 1 && len(q.Options) > 0 && !q.IsSecret && len(res.Options) > 0:
					values = res.Options
				case a == "":
					if q.IsOther && (q.IsSecret || len(q.Options) == 0) {
						continue
					}
					return nil, false
				case !q.IsSecret && (q.MultiSelect || q.Question.MultiSelect) && !slices.ContainsFunc(q.Options, func(o proto.QuestionOption) bool { return o.Label == a }):
					values = strings.FieldsFunc(a, func(ch rune) bool { return ch == ',' || ch == '\n' })
					for i := range values {
						values[i] = strings.TrimSpace(values[i])
					}
				}
				answers[q.ID] = map[string]any{"answers": values}
			}
			return map[string]any{"answers": answers}, len(answers) > 0 || (len(r.Questions) > 0 && res.Allow != nil && *res.Allow)
		}
	case "mcpServer/elicitation/request":
		if r.Meta.Kind == "mcp_tool_call" {
			ix.Kind, ix.ToolName, ix.Summary = proto.IxPermission, "mcp__"+r.ServerName, r.Message
			ix.ToolInput, _ = json.Marshal(r.Meta.ToolParams)
		} else {
			switch r.Mode {
			case "form", "openai/form", "openaiForm", "url", "openai/userVerification":
			default:
				return
			}
			ix.Kind, ix.MCPServerName, ix.CanCancel = proto.IxElicitation, r.ServerName, true
			ix.Elicitation = &proto.Elicitation{Mode: r.Mode, Message: firstNonEmpty(r.Message, r.Description, r.Title),
				RequestedSchema: r.RequestedSchema, URL: r.URL, ID: r.ElicitationID}
		}
		response = func(res proto.Resolution) (any, bool) {
			action := res.Action
			switch {
			case res.Cancel:
				action = "cancel"
			case action == "" && res.Allow != nil && *res.Allow:
				action = "accept"
			case action == "" && res.Allow != nil:
				action = "decline"
			}
			var content map[string]any
			if action == "accept" {
				content = res.Content
				if content == nil {
					content = map[string]any{}
				}
			} else if action != "decline" && action != "cancel" {
				return nil, false
			}
			return map[string]any{"action": action, "content": content, "_meta": nil}, true
		}
	default:
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	ask := &remoteAsk{cancel: cancel, thread: r.ThreadID, interaction: ix.ID}
	c.mu.Lock()
	if !c.ready || c.finished[key] || c.asks[key] != nil {
		c.mu.Unlock()
		cancel()
		return
	}
	c.asks[key] = ask
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			if c.asks[key] == ask {
				delete(c.asks, key)
			}
			c.mu.Unlock()
			cancel()
		}()
		res, ok := c.askRemote(ctx, ix)
		if !ok {
			return
		}
		c.mu.Lock()
		waitReady := c.threads[r.ThreadID].ready
		c.mu.Unlock()
		if waitReady != nil {
			select {
			case <-waitReady:
			case <-ctx.Done():
				return
			}
		}
		owner, _, err := c.n.codexOwner(t.publicID)
		result, valid := response(res)
		if err != nil || owner != c || !valid {
			return
		}
		c.mu.Lock()
		cur := c.threads[r.ThreadID]
		if c.asks[key] != ask || c.finished[key] || !c.ready || !cur.joined || cur.provisional || ctx.Err() != nil {
			c.mu.Unlock()
			return
		}
		c.finished[key] = true
		delete(c.asks, key)
		c.mu.Unlock()
		c.wire.reply(m.ID, result)
		// Legacy denials carry their own feedback.
		if m.Method != "execCommandApproval" && m.Method != "applyPatchApproval" && !res.Cancel && res.Action != "cancel" &&
			ix.Kind == proto.IxPermission && res.Allow != nil && !*res.Allow && strings.TrimSpace(res.Message) != "" {
			sctx, stop := context.WithTimeout(c.ctx, 20*time.Second)
			defer stop()
			c.sendDecision(sctx, t.publicID, prompts.RenderRefused(strings.TrimSpace(res.Message)))
		}
	}()
}

// The Codex observer forwards permission and elicitation cancellations as runtime decisions.
func (c *codexRemote) askRemote(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool) {
	n := c.n
	var res proto.Resolution
	if n.peer == nil || ctx.Err() != nil {
		return res, false
	}
	defer n.enterActiveAsk(ctx, ix)()
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	err := n.peer.Call(ctx, "interaction.create", map[string]any{"interaction": ix, "origin": n.assistantOrigin(ix.SessionID)}, &res)
	if err != nil {
		_ = n.peer.Notify("interaction.cancel", map[string]any{"id": ix.ID, "created_at": ix.CreatedAt})
	}
	validCancel := ix.Kind != proto.IxQuestion || (ix.CanCancel && res.IsQuestionCancel())
	return res, err == nil && ctx.Err() == nil && !res.Dismiss && !res.Remembered && res.AnsweredBy == "" && !res.Late && (!res.Cancel || validCancel)
}

// confirmPlan waits off the app-server read loop.
func (c *codexRemote) confirmPlan(ctx context.Context, t remoteThread, plan *remotePlan) {
	defer plan.cancel()
	if ctx.Err() != nil || c.n.sessionBlocked(t.publicID, t.cwd) {
		return
	}
	now := time.Now().UTC()
	ix := proto.Interaction{ID: codexInteractionID(t.publicID, "plan", plan.item, "", ""), SessionID: t.publicID,
		Cwd: t.cwd, SessionTitle: t.title, Kind: proto.IxPlan, Agent: "codex", ToolUseID: plan.item,
		Plan: plan.text, PlanThen: c.n.planThen(t.publicID), CreatedAt: now, ExpiresAt: now.Add(nodeclient.HookTimeout)}
	res, ok := c.askRemote(ctx, ix)
	if !ok || res.Cancel || res.Approve == nil {
		return
	}
	owner, current, err := c.n.codexOwner(t.publicID)
	if err != nil || owner != c || current.plan != plan || current.turn != "" {
		return
	}
	ctx, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	var next struct{ Prompt string }
	if *res.Approve {
		params := map[string]string{"threadId": t.id, "markdown": plan.text}
		if err := c.wire.call(ctx, "thread/prepareApprovedPlan", params, &next); err != nil {
			c.n.logf("codex %s: prepare approved plan: %v", t.publicID, err)
			return
		}
	} else if feedback := strings.TrimSpace(res.Feedback); feedback != "" {
		next.Prompt = prompts.RenderRefused(feedback)
	}
	if next.Prompt != "" {
		c.sendDecision(context.WithValue(ctx, codexPlanDecisionKey{}, *res.Approve), t.publicID, next.Prompt)
	}
}

func (c *codexRemote) sendDecision(ctx context.Context, id, text string) {
	if ctx.Err() == nil {
		if err := c.n.sendCodex(ctx, id, text, nil); err != nil {
			c.n.logf("codex %s: send decision follow-up: %v", id, err)
		}
	}
}

// compactJSON is a raw JSON value on one line ("" for none).
func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}
