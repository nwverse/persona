package extwire

import "encoding/json"

// SettingValueDocument is the JSON value approved for an extension setting. Its schema belongs to the extension.
type SettingValueDocument json.RawMessage

func (d SettingValueDocument) MarshalJSON() ([]byte, error) {
	return json.RawMessage(d).MarshalJSON()
}

func (d *SettingValueDocument) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(d).UnmarshalJSON(data)
}

// SettingDurableArgs is the approved setting mutation persisted in a durable card.
type SettingDurableArgs struct {
	Action string               `json:"action"`
	Key    string               `json:"key"`
	Value  SettingValueDocument `json:"value,omitempty"`
	ID     SettingID            `json:"id,omitempty"`
}

// SettingID identifies one item in a collection-valued setting.
type SettingID string

// SettingDurableMeta is the proposal summary and expected configuration digest.
type SettingDurableMeta struct {
	Proposal       string `json:"proposal"`
	ExpectedDigest string `json:"expected_digest"`
}
