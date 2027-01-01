package storage

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// EncodeOwnerRecord encodes one record as a JSON line.
func EncodeOwnerRecord(collection extension.RecordCollection, record extension.StorageRecord) ([]byte, error) {
	out := extwire.OwnerRecord{Collection: string(collection), Key: string(record.Key), Seq: strconv.FormatInt(int64(record.Seq), 10),
		SortKeyB64: base64.StdEncoding.EncodeToString(record.SortKey)}
	if json.Valid(record.Data) && utf8.Valid(record.Data) {
		out.Data = extwire.OwnerRecordData(record.Data)
	} else {
		encoded := base64.StdEncoding.EncodeToString(record.Data)
		out.DataB64 = &encoded
	}
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(out)
	return line.Bytes(), err
}
