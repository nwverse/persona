package larkxdm

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MemoryFile is one selected owner memory file returned by the root memory tool.
type MemoryFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// MemoryContents maps the memory tool's file list to name->content.
func MemoryContents(files []MemoryFile) map[string]string {
	out := make(map[string]string, len(files))
	for _, f := range files {
		out[f.Name] = f.Content
	}
	return out
}

// ModelReview is the hub model's review verdict payload.
type ModelReview struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// ParseModelReview decodes the hub model's review verdict.
func ParseModelReview(raw string) reviewDecision {
	var out ModelReview
	_ = json.Unmarshal([]byte(raw), &out)
	return reviewDecision{Action: out.Action, Reason: out.Reason}
}

// SessionMatches reports whether a guest session belongs to the same DM key,
// allowing either the pre-adoption placeholder id or the runtime session id.
func SessionMatches(key, requestSession, session, kind, larkxKey, runtimeSession string) bool {
	if session == requestSession {
		return true
	}
	return kind == GuestKind && larkxKey == key && (runtimeSession == session || session == requestSession)
}

// AuditPayload builds the metadata-only audit params for the manager.
func AuditPayload(action, reason string, turn assistantwire.LarkxDMGuestTurn, session string) assistantwire.LarkxDMGuestAudit {
	return assistantwire.LarkxDMGuestAudit{Action: action, Reason: reason, ChatID: turn.ChatID,
		SenderID: turn.SenderID, Request: turn.RequestID, Session: session}
}

// SendPayload builds the channel send params for a reviewed DM answer.
func SendPayload(chatID, requestID, text string) map[string]any {
	return map[string]any{"channel": "larkx", "ref": "larkxdm:" + requestID, "text": text, "kind": "answer", "reply_to": requestID}
}

// DecisionCaller is the owner-decision caller identity for larkx DM drafts.
func DecisionCaller() (string, assistantwire.OutsideDecisionSourceKind) {
	return DecisionCallerKey, assistantwire.OutsideDecisionSourceKindApp
}

// StopOutcome classifies a session.stop RPC result. A missing/retired pane is success;
// any other transport failure is retryable (the durable pending flag is kept).
func StopOutcome(err error, retired bool) bool {
	return err == nil || retired
}
