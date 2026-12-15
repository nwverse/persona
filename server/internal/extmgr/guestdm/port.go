// Package guestdm is the domain-neutral contract for one allowlisted visitor-DM path.
//
//persona:layer library
package guestdm

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Channel is the channel contribution that carries visitor messages.
const Channel = "larkx"

// Host is the manager surface needed by admission and hand-over.
type Host interface {
	ConfigRaw() json.RawMessage
	Audit(action, reason string, fields map[string]any)
	CallAssistant(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) error
}

// Service admits and forwards visitor messages. Receive returns false when raw
// is not a visitor event that this service owns.
type Service interface {
	Receive(ctx context.Context, h Host, raw json.RawMessage) (bool, error)
}

// NopService fails closed for manager assemblies without the concrete component.
type NopService struct{}

func (NopService) Receive(context.Context, Host, json.RawMessage) (bool, error) {
	return false, nil
}

// HasGuestMarker selects the separate visitor path before ordinary owner receive.
func HasGuestMarker(raw json.RawMessage) bool {
	var in struct {
		Message struct {
			Guest json.RawMessage `json:"guest"`
		} `json:"message"`
	}
	return json.Unmarshal(raw, &in) == nil && len(in.Message.Guest) > 0 && string(in.Message.Guest) != "null"
}

// Audit forwards assistant metadata without question, draft or answer content.
func Audit(h Host, a assistantwire.LarkxDMGuestAudit) {
	if a.Action == "" || len(a.Action) > 40 {
		return
	}
	h.Audit(a.Action, a.Reason, map[string]any{"chat_id": a.ChatID, "sender_id": a.SenderID,
		"request_id": a.Request, "session_id": a.Session})
}
