package startflow

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ClearContentTaintExact reports whether params carries an exact top-level "clear_content_taint": true
// entry with no case-variant or duplicate keys that Go's case-insensitive JSON decoder would also match.
func ClearContentTaintExact(params json.RawMessage) bool {
	if len(params) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := false
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		var val json.RawMessage
		if err != nil || !ok || dec.Decode(&val) != nil {
			return false
		}
		if strings.EqualFold(key, proto.ParamClearContentTaint) {
			if seen || key != proto.ParamClearContentTaint || strings.TrimSpace(string(val)) != "true" {
				return false
			}
			seen = true
		}
	}
	if _, err := dec.Token(); err != nil {
		return false
	}
	_, err := dec.Token()
	return seen && err == io.EOF
}

// WithSessionID is params with session_id replaced.
func WithSessionID(params json.RawMessage, id string) json.RawMessage {
	return WithParam(params, "session_id", id)
}

// WithParam is params with key set to value; params that are not a JSON object
// pass through unchanged.
func WithParam(params json.RawMessage, key string, value string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(params, &m) != nil || m == nil {
		return params
	}
	m[key], _ = json.Marshal(value)
	b, err := json.Marshal(m)
	if err != nil {
		return params
	}
	return b
}

// ParseRouteParamStrict extracts an optional manager-supplied `route` from RPC params, distinguishing an absent or
// null route from an explicitly supplied malformed route.
func ParseRouteParamStrict(params json.RawMessage) (route proto.SessionRouteRef, present, valid bool) {
	if !bytes.Contains(params, []byte(`"route"`)) {
		return proto.SessionRouteRef{}, false, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(params, &fields) != nil {
		return proto.SessionRouteRef{}, false, false
	}
	raw, ok := fields["route"]
	if !ok {
		return proto.SessionRouteRef{}, false, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return proto.SessionRouteRef{}, false, false
	}
	var r proto.SessionRouteRef
	if json.Unmarshal(trimmed, &r) != nil || !r.Valid() {
		return r, true, false
	}
	return r, true, true
}
