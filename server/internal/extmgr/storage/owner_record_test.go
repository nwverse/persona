package storage_test

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
)

// The store keeps bytes, not JSON: what is not JSON text is exported as base64, never dropped or altered.
func TestOwnerRecordKeepsEveryValue(t *testing.T) {
	for _, value := range []string{`{"a":"<b> & c"}`, `12345678901234567890`, `null`, ``, "plain text", "\"\xff\"", "\x00\x01"} {
		raw, err := storage.EncodeOwnerRecord("entries", extension.StorageRecord{Key: "k", Seq: 7, SortKey: []byte{1}, Data: []byte(value)})
		if err != nil {
			t.Fatal(err)
		}
		var record extwire.OwnerRecord
		if err := json.Unmarshal(raw, &record); err != nil || record.Seq != "7" || record.SortKeyB64 != "AQ==" {
			t.Fatalf("%q: %s %v", value, raw, err)
		}
		got := string(record.Data)
		if record.DataB64 != nil {
			decoded, err := base64.StdEncoding.DecodeString(*record.DataB64)
			if err != nil {
				t.Fatal(err)
			}
			got = string(decoded)
		}
		if got != value {
			t.Fatalf("%q came back as %q in %s", value, got, raw)
		}
	}
}
