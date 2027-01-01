package extwire

import "encoding/json"

// OwnerRecordData is one stored extension record whose payload is valid JSON.
type OwnerRecordData json.RawMessage

func (d OwnerRecordData) MarshalJSON() ([]byte, error) {
	return json.RawMessage(d).MarshalJSON()
}

func (d *OwnerRecordData) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(d).UnmarshalJSON(data)
}

// OwnerRecord is one record as the owner reads it. Data is the stored value when it is JSON text; any other value is
// in DataB64.
type OwnerRecord struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	Seq        string          `json:"seq"`
	SortKeyB64 string          `json:"sort_key_b64,omitempty"`
	Data       OwnerRecordData `json:"data,omitempty"`
	DataB64    *string         `json:"data_b64,omitempty"`
}
