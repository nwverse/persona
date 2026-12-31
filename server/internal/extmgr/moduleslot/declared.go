package moduleslot

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
)

// OnlyItem reports whether raw, a package's contributions to one point, is exactly the one approved item.
func OnlyItem[T any](raw json.RawMessage, approved T) bool {
	var items []T
	return DecodeStrict(raw, &items) == nil && len(items) == 1 && reflect.DeepEqual(items[0], approved)
}

// DecodeStrict reads one JSON value without unknown fields or anything after it.
func DecodeStrict(raw json.RawMessage, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}
