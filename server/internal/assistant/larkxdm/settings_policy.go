package larkxdm

import (
	"context"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// GuestLedger is the narrow guest-record surface used before tool discovery.
type GuestLedger interface {
	PutGuest(ctx context.Context, session string, rec meetingsessionwire.GuestRecord) error
}

// RegisterGuest records a private-DM guest before the node discovers its tools.
func RegisterGuest(ctx context.Context, ledger GuestLedger, machine, id, key string, tools []string) error {
	return ledger.PutGuest(ctx, id, GuestRecord(machine, id, key, tools))
}

// BoolPolicy is a nil-safe owner setting reader.
func BoolPolicy(value *bool) func(context.Context) bool {
	return func(context.Context) bool { return value != nil && *value }
}

// BoolOn reports a nil-safe boolean setting.
func BoolOn(value *bool) bool { return value != nil && *value }

// FullStartVisitor returns the visitor origin fields for a full DM start.
func FullStartVisitor(enabled bool, id string) (bool, string) {
	if enabled {
		return false, ""
	}
	return true, id
}

// SettingChangeKey is the localization key for the owner setting change card.
const SettingChangeKey = "assistant-settings_tool.change_larkx_guest_full_session_unrestricted"

// PolicyFrom returns a context-independent policy for a settings snapshot.
func PolicyFrom(value *bool) func(context.Context) bool { return BoolPolicy(value) }

// GuestTools returns the private-DM tools registered before tool discovery.
func GuestTools(tools []string) []string {
	if len(tools) == 0 {
		return []string{ReplyTool}
	}
	return tools
}

// GuestRecord builds the private-DM guest record registered before tool discovery.
func GuestRecord(machine, session, key string, tools []string) meetingsessionwire.GuestRecord {
	return meetingsessionwire.GuestRecord{MachineID: wireids.MachineID(machine), Tools: GuestTools(tools), Kind: meetingsessionwire.GuestKindLarkXDM, LarkxDM: key}
}
