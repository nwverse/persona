package access

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxReadOnlyTools are the assistant-owned tools an Inbox handling chat may call itself. Everything not listed is
// denied by default: a newly added outbound, interruption, delegation, scheduling or settings tool must not become an
// Inbox bypass merely because this policy was written before it. kb_update is the documented internal-memory exception;
// it cannot send to another person. Suggestions and drafts remain available, and their confirmed execution uses runTool.
var readOnlyTools = map[string]bool{
	"inbox_suggest": true, "inbox_draft": true, "inbox_folders": true, "inbox_list": true, "inbox_get": true,
	"kb_search": true, "kb_list": true, "kb_get": true, "kb_update": true, "kb_history_status": true,
	"machines_list": true, "agents_list": true, "agent_read": true,
	"conversations_list": true, "conversation_read": true, "view_get": true, "task_scope": true,
	"repositories_list": true, "repository_get": true, "review_shares_list": true, "review_comments_get": true, "todo_repositories_get": true,
	// The canonical task lookups and their legacy aliases only read; the Inbox draft prompt points at task_list.
	"task_list": true, "task_get": true, "todo_list": true, "todo_get": true, "personal_todo_list": true,
	"list_followups": true, "list_places": true, "model_profiles_list": true, "model_profile_get": true,
}

// Phone tools have no ReadTools/Actions metadata. Keep an explicit read-only catalog and fail closed for new or mixed
// tools: phone_notify, messages/calls, alarms, shortcuts, media, clipboard writes and device controls all stay behind
// inbox_suggest. These reads do not notify or change the phone (maps_route, unlike maps_navigate, opens nothing).
var readOnlyPhoneTools = map[string]bool{
	"phone_contacts_search": true, "phone_calendar_events": true, "phone_reminders_list": true,
	"phone_location_current": true, "phone_location_search": true, "phone_maps_search_nearby": true, "phone_maps_route": true,
	"phone_health_summary": true, "phone_workouts_recent": true, "phone_workout_detail": true,
	"phone_health_types": true, "phone_health_samples": true, "phone_health_sources": true, "phone_medications": true,
	"phone_photos_recent": true, "phone_photo_get": true, "phone_photos_albums": true,
	"phone_photos_contact_sheet": true, "phone_photos_review_status": true,
	"phone_device_info": true, "phone_clipboard_get": true,
	"phone_alarms_list": true, "phone_shortcuts_list": true, "phone_music_snapshot": true, "phone_home_list": true,
	"phone_notifications_list": true, "phone_write_queue_list": true,
}

// ReadOnlyCatalog returns copies of the two read-only tool catalogues for the approval mirror's pure classification.
// Callers cannot mutate the policy's package-level tables through the returned maps.
func ReadOnlyCatalog() (tools, phones map[string]bool) {
	tools = make(map[string]bool, len(readOnlyTools))
	for name, allowed := range readOnlyTools {
		tools[name] = allowed
	}
	phones = make(map[string]bool, len(readOnlyPhoneTools))
	for name, allowed := range readOnlyPhoneTools {
		phones[name] = allowed
	}
	return tools, phones
}

// HasAgentSession reports whether session is an Inbox handling agent session. An unreadable Inbox store returns an
// error so callers fail closed.
func (a *Access) HasAgentSession(ctx context.Context, session string) (bool, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return false, nil
	}
	if err := a.host.Ready(ctx); err != nil {
		return false, err
	}
	return a.book.HasAgentSession(session), nil
}

// IsModelCall uses the node's attested origin first, covering the window before assistant.send returns and the
// manager records it. The manager's own origin book covers older nodes and direct Tool calls. A recorded Inbox origin
// wins over a missing or different hint, so a downgrade cannot turn an existing handling chat into an ordinary one.
func (a *Access) IsModelCall(ctx context.Context, machine, session, originHint string) bool {
	if originHint == conversationhistory.OriginInbox {
		return true
	}
	inbox, known := a.host.OriginInbox(ctx, machine, session)
	if !known {
		// An unreadable origin book is not evidence of an ordinary conversation. In particular, an older node without an
		// origin hint must not turn a persisted Inbox handling session into an unrestricted one during a store outage.
		return true
	}
	return inbox
}

// ManagerOriginDecision returns the only origin attestation a node may trust. A new conversation carries the manager's
// own start origin; an existing one requires a successful origin-book read. A store error is unknown, never ordinary.
func (a *Access) ManagerOriginDecision(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool) {
	if newConversation {
		return startOrigin, true
	}
	o, known := a.host.OriginOf(ctx, session)
	if !known {
		return "", false
	}
	if !o.Noted() {
		// Backfill is asynchronous. A missing record is not positive evidence of an ordinary conversation: a legacy
		// Inbox handling chat can reach this path before its first backfill completes. A current guest registration is
		// separate manager-owned evidence; guests never share the assistant's origin book.
		guest, err := a.host.GuestOf(ctx, machine, session)
		return "", err == nil && guest
	}
	if o.Is(conversationhistory.OriginInbox) || o.Is(conversationhistory.OriginAside) {
		// Keep the side's source identity across node reloads; Inbox policy remains independently enforced.
		if !o.OnMachine(machine, a.host.SameMachine) {
			return "", false
		}
		return o.Kind(), true
	}
	return "", true
}

// ModelRefusal applies only to model/node tool entry points, never runTool. Owner-confirmed reply, Agent and to-do
// execution deliberately takes the latter path as the owner's action.
func (a *Access) ModelRefusal(ctx context.Context, machine, session, originHint, name string) (proto.ToolResult, bool) {
	originUnknown := false
	if originHint != conversationhistory.OriginInbox {
		_, known := a.host.OriginOf(ctx, session)
		originUnknown = !known
	}
	if !a.IsModelCall(ctx, machine, session, originHint) {
		return proto.ToolResult{}, false
	}
	// Every read profile only narrows the ordinary read-only set below. An intrinsically denied tool therefore needs no
	// configuration RPC: refuse it directly, preserving that denial even while fresh configuration is unavailable.
	if !readOnlyTools[name] && !readOnlyPhoneTools[name] {
		known, readOnly := a.host.ToolAccess(name)
		if !known || !readOnly {
			if strings.TrimSpace(name) == "" {
				name = "this tool"
			}
			return proto.TextResult("Inbox conversations cannot call "+name+" directly because it may send, interrupt, delegate, "+
				"or change external state. Use inbox_suggest; the owner-confirmed action will run separately.", true), true
		}
	}
	fullCfg, configErr := a.host.FreshConfig(ctx)
	if configErr != nil {
		return proto.TextResult("Inbox read policy is temporarily unavailable; no source or other tool read was performed.", true), true
	}
	agentCfg := fullCfg.Agent
	if originUnknown && agentCfg.ReadProfile != "" {
		// A potentially Inbox-originated session cannot use a configured read-profile allowlist while its origin is
		// unknown. The default profile still admits only the ordinary Inbox read-only tools below, with outward filtering.
		return proto.TextResult("The conversation origin is temporarily unavailable; no source or other tool read was performed.", true), true
	}
	if agentCfg.ReadProfile != "" {
		// Suggestions never read another source. Every other tool is denied for an unknown profile; source_only admits
		// only an explicitly named connector tool whose registered interface is read-only.
		if name == "inbox_suggest" || name == "inbox_draft" {
			return proto.ToolResult{}, false
		}
		if agentCfg.ReadProfile == "source_only" {
			if name == "lark_search" || name == "larkcli_search" || a.host.ConnectorTool(name) && strings.HasSuffix(name, "_search") {
				// Global search becomes allowlistable only for a selected source with an active visibility boundary, where
				// the provider declaration and the manager's post-result filter apply. Preserve the legacy refusal otherwise.
				source, kind, _, known := a.host.VisibilityTool(name)
				visibility := fullCfg.Visibility
				if !known || kind != "search" || visibility == nil || !visibility.DirectChats && len(visibility.Chats) == 0 ||
					!visibility.AppliesTo(source) {
					return proto.TextResult("This Inbox read profile does not allow global search; read a named source chat instead.", true), true
				}
			}
			for _, allowed := range agentCfg.ConnectorTools {
				if name != allowed {
					continue
				}
				if a.host.ConnectorTool(name) {
					if known, readOnly := a.host.ToolAccess(name); known && readOnly {
						return proto.ToolResult{}, false
					}
				}
			}
		}
		return proto.TextResult("This Inbox read profile does not allow "+name+"; use only the current item's source context.", true), true
	}
	if readOnlyTools[name] || readOnlyPhoneTools[name] {
		return proto.ToolResult{}, false
	}
	if known, readOnly := a.host.ToolAccess(name); known && readOnly {
		return proto.ToolResult{}, false
	}
	// Unknown tools are denied too. In particular, a connector Action is never mistaken for a read because its name
	// happens not to end in _send, and future extension/phone tools cannot silently widen the outbound surface.
	if strings.TrimSpace(name) == "" {
		name = "this tool"
	}
	return proto.TextResult("Inbox conversations cannot call "+name+" directly because it may send, interrupt, delegate, "+
		"or change external state. Use inbox_suggest; the owner-confirmed action will run separately.", true), true
}
