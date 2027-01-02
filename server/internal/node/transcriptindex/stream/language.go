package stream

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textlang"
)

// MarkTextLangRaw is textlang.MarkItems for the items under field of a runtime's batch; a batch with no assistant item,
// or one that does not read as items, passes as it came.
func MarkTextLangRaw(raw json.RawMessage, field string) json.RawMessage {
	if !bytes.Contains(raw, []byte(`"assistant"`)) {
		return raw
	}
	var batch map[string]json.RawMessage
	var items []proto.Item
	if json.Unmarshal(raw, &batch) != nil || json.Unmarshal(batch[field], &items) != nil || !textlang.MarkItems(items) {
		return raw
	}
	b, err := json.Marshal(items)
	if err != nil {
		return raw
	}
	batch[field] = b
	out, err := json.Marshal(batch)
	if err != nil {
		return raw
	}
	return out
}
