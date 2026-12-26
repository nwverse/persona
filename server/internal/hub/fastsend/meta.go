package fastsend

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/devicewire"
)

type persistedMeta struct {
	Lang               string            `json:"lang,omitempty"`
	Person             bool              `json:"person,omitempty"`
	LegacyAppOwner     bool              `json:"legacy_app_owner,omitempty"`
	OriginDeviceID     string            `json:"origin_device_id,omitempty"`
	PrincipalID        string            `json:"principal_id,omitempty"`
	PrincipalRole      string            `json:"principal_role,omitempty"`
	Caller             devicewire.Caller `json:"caller,omitempty"`
	HoldsAgentMessages bool              `json:"holds_agent_messages,omitempty"`
	OpID               string            `json:"op_id,omitempty"`
}

// EncodeMeta serializes request provenance and caller metadata for durable async delivery.
func EncodeMeta(lang string, person, legacyOwner bool, originDeviceID, principalID, principalRole string, caller devicewire.Caller, holds bool, opID string) json.RawMessage {
	raw, err := json.Marshal(persistedMeta{
		Lang:               lang,
		Person:             person,
		LegacyAppOwner:     legacyOwner,
		OriginDeviceID:     originDeviceID,
		PrincipalID:        principalID,
		PrincipalRole:      principalRole,
		Caller:             caller,
		HoldsAgentMessages: holds,
		OpID:               opID,
	})
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

// DecodeMeta restores persisted delivery metadata. Missing or malformed JSON yields safe zero defaults.
func DecodeMeta(raw json.RawMessage) (lang string, person, legacyOwner bool, originDeviceID, principalID, principalRole string, caller devicewire.Caller, holds bool, opID string) {
	var m persistedMeta
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m.Lang, m.Person, m.LegacyAppOwner, m.OriginDeviceID, m.PrincipalID, m.PrincipalRole, m.Caller, m.HoldsAgentMessages, m.OpID
}
