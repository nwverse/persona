package larkxdm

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
