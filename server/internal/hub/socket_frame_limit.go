package hub

import "encoding/json"

const featureSnapshotPages = "ws_snapshot_pages_v1"
const socketFrameBytes = 4 << 20

func (c *client) boundedSocketFrame(frame []byte) []byte {
	if len(frame) <= socketFrameBytes || !c.urlFeatures[featureSnapshotPages] {
		return frame
	}
	var meta struct {
		Type      string `json:"type"`
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		EventSeq  int64  `json:"event_seq"`
	}
	if err := json.Unmarshal(frame, &meta); err != nil {
		return []byte(`{"type":"error","code":"ws_frame_unavailable","retryable":false}`)
	}
	code := "ws_frame_unavailable"
	switch meta.Type {
	case "items", "item_delta", "delta", "revs":
		code = "ws_items_page_required"
	case "machines", "sessions", "sessions_delta", "sessions_list", "session":
		code = "ws_sessions_page_required"
	case "hello":
		code = "ws_hello_too_large"
	}
	hint := map[string]any{"type": "error", "code": code, "retryable": false}
	if len(meta.MachineID) <= 1024 && meta.MachineID != "" {
		hint["machine_id"] = meta.MachineID
		if len(meta.SessionID) <= 4096 && meta.SessionID != "" {
			hint["session_id"] = meta.SessionID
		}
	}
	if meta.EventSeq > 0 {
		hint["event_seq"] = meta.EventSeq
	}
	encoded, _ := json.Marshal(hint)
	return encoded
}
