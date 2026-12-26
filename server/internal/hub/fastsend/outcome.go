package fastsend

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/proto"
)

// CanFastSend reports whether a message request is eligible for persist-first async delivery.
// Requests that require synchronous HTTP semantics (approval replies, strict annotations, terminal agent
// messages, answer-only sends, launcher/engine switches, clear-draft retries, todo handoffs, fresh starts,
// Codex awaiting first message, external terminal sessions, or sends without a client_msg_id) remain synchronous.
func CanFastSend(p map[string]any, strict, terminal, answerOnly, fresh, awaitingFirst, external bool, todoID, clientMsgID string) bool {
	if clientMsgID == "" || strict || terminal || answerOnly || fresh || awaitingFirst || external || todoID != "" {
		return false
	}
	if v, _ := p["approval_reply_to"].(string); strings.TrimSpace(v) != "" {
		return false
	}
	if apply, _ := p["apply_switch"].(bool); apply {
		return false
	}
	if v, _ := p["clear_draft"].(string); strings.TrimSpace(v) != "" {
		return false
	}
	return true
}

// ClassifyOutcome maps the buffered sendMessageOnce HTTP status and body into a hub_fast_sends
// transition, whether the worker should retry with backoff, and the WebSocket MessageSendStatus to emit.
func ClassifyOutcome(status int, body []byte) (dbState string, retryable bool, eventState proto.MessageSendStatus, errText string) {
	var parsed struct {
		Delivered string `json:"delivered"`
		Code      string `json:"code"`
		Error     string `json:"error"`
		Detail    string `json:"detail"`
		Retryable bool   `json:"retryable"`
	}
	_ = json.Unmarshal(body, &parsed)
	errText = parsed.Detail
	if errText == "" {
		errText = parsed.Error
	}
	if errText == "" {
		errText = parsed.Code
	}
	sendState, _, forget := clientop.ConvergeSendResult(status, body)
	switch {
	case status == http.StatusOK:
		return db.FastSendStateDone, false, proto.MessageSendDelivered, ""
	case status == http.StatusAccepted && parsed.Delivered == db.SendStateLater:
		return db.FastSendStateLater, false, proto.MessageSendKept, errText
	case parsed.Delivered == db.SendStateUnknown || sendState == proto.MessageSendUnknown:
		return db.FastSendStateUnknown, false, proto.MessageSendUnknown, errText
	case forget && isRetryablePreDelivery(status, parsed.Code, parsed.Retryable):
		return "", true, "", errText
	default:
		return db.FastSendStateFailed, false, proto.MessageSendFailed, errText
	}
}

func isRetryablePreDelivery(status int, code string, retryable bool) bool {
	if retryable {
		return true
	}
	switch code {
	case assistantwire.CodeAssistantOffline,
		devicewire.CodeNodeReconnecting,
		"node_offline",
		"machine_offline",
		"receipt_unavailable":
		return true
	}
	return status == http.StatusServiceUnavailable || status == http.StatusBadGateway || status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout
}
