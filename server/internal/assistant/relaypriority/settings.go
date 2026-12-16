package relaypriority

// AlertMinutesOf is the effective relay_queue_alert_minutes value: nil or
// non-positive means reminders are disabled (0).
func AlertMinutesOf(v *int) int {
	if v == nil || *v <= 0 {
		return 0
	}
	return *v
}

// BoolPtrOn reports an explicit *bool switch that defaults off.
func BoolPtrOn(v *bool) bool { return v != nil && *v }

// ChatReplyRelayOn reports the chat_reply_relay switch, off unless set true.
func ChatReplyRelayOn(v *bool) bool { return BoolPtrOn(v) }
