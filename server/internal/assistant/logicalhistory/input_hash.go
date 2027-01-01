package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// QueuedInputParams retains dispatch options but leaves automatic prompts for
// the manager to refresh when it delivers the queued input.
func QueuedInputParams(p map[string]any) map[string]any {
	params := maps.Clone(p)
	delete(params, "supervision_instructions")
	delete(params, "supervision_role")
	delete(params, "direct_leader")
	delete(params, "style_instructions")
	delete(params, assistantwire.SystemPromptParam)
	delete(params, assistantwire.SessionProfileParam)
	return params
}

// CanonicalizeLogicalInputParams excludes the route and policy chosen for this
// attempt. Unknown fields remain part of the identity so new content cannot
// silently collide with an existing receipt.
func CanonicalizeLogicalInputParams(p map[string]any) map[string]any {
	params := QueuedInputParams(p)
	for _, key := range []string{
		"machine_id", "launcher", "launch", "agent_type", "model", "model_aliases", "effort", "speed",
		"runtime", "channel", "exec", "external", "config_dir", "model_fingerprint", "proc_fingerprint",
		"tier", "service_tier", "ultracode", "orchestrator", "agy_mode", "model_source",
		"is_main", "is_leader", "follows_setting", "lang",
		"claude_interactive", "tui_submit_confirm", "main_compact_window", "idle_compaction", "cache_keepalive",
		"interject", "interject_background", "hold_pushes", "supervise_round", "categories", "categories_unknown",
		"origin", "origin_known", "permission_mode", "permission_mode_explicit", "default_permission_mode", "inbox_permission_mode",
	} {
		delete(params, key)
	}
	// The manager can refresh the timestamp when detecting the same external data again.
	if taint, ok := params["content_taint"].(map[string]any); ok {
		copy := maps.Clone(taint)
		delete(copy, "marked_at")
		params["content_taint"] = copy
	}
	return params
}

// InputTransport retains caller and submission provenance. The queued call
// keeps its timeout, but the time budget of an attempt cannot identify input.
func InputTransport(ctx context.Context, forReceipt bool) *devicewire.NodeCall {
	original, ok := ctx.Value(LogicalTransportKey{}).(devicewire.NodeCall)
	if !ok {
		return nil
	}
	original.Params, original.Fallback = nil, nil
	original.Request = ""
	if forReceipt {
		original.TimeoutMS = 0
	}
	return &original
}

// InputReceiptError distinguishes definitive refusals from transient store failures.
func InputReceiptError(seen string, err error) error {
	none := json.RawMessage(`{"delivered":"none"}`)
	switch {
	case errors.Is(err, db.ErrMessageIdentityReused):
		return &rpc.Error{Code: "message_identity_reused", Message: err.Error(), Data: none}
	case err == nil && seen == db.ConversationInputDismissed:
		return &rpc.Error{Code: "input_dismissed", Message: "conversation input dismissed", Data: none}
	}
	return err
}

// deviceAssistantAside matches aside.DeviceAssistantAside without coupling logicalhistory to aside.
const deviceAssistantAside = "assistant.aside"

// CloneLogicalParams returns a shallow copy of p targeted at active's physical session.
func CloneLogicalParams(p map[string]any, active logwire.Segment) map[string]any {
	out := maps.Clone(p)
	if out == nil {
		out = map[string]any{}
	}
	out["session_id"] = active.SessionID
	return out
}

// CloneLogicalMethodParams returns a shallow copy of p targeted at active's physical session.
// For assistant.aside on a switched segment, it also supplies optional side_of naming the public
// logical conversation ID so updated nodes persist the logical parent directly (older nodes ignore it).
func CloneLogicalMethodParams(method string, p map[string]any, logicalID string, active logwire.Segment) map[string]any {
	out := CloneLogicalParams(p, active)
	if method == deviceAssistantAside && logicalID != "" && logicalID != active.SessionID {
		if cur, _ := out["side_of"].(string); cur == "" {
			out["side_of"] = logicalID
		}
	}
	return out
}

// PublicBranchOrAsideReply keeps the newly created branch or side chat's session_id intact while
// rewriting an assistant.aside reply's parent field from the hidden physical segment ID back to
// the public logical conversation ID.
func PublicBranchOrAsideReply(method string, raw json.RawMessage, logicalID string) json.RawMessage {
	if method != deviceAssistantAside || logicalID == "" {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	if _, ok := obj["parent"]; !ok {
		return raw
	}
	encoded, err := json.Marshal(logicalID)
	if err != nil {
		return raw
	}
	obj["parent"] = encoded
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
