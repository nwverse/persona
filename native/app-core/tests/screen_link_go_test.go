// Compiled alongside the node's own wire tests with go test -overlay.
package screenlink

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Use the real reader, offset validator and fixture codec. Go's fixture number
// adapter uses float64, so the driver stays within its exact integer range.
func TestNativeLinkReference(t *testing.T) {
	dir := os.Getenv("PERSONA_FRAME_TRACE")
	data, err := os.ReadFile(filepath.Join(dir, "link.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []string
	if err := json.Unmarshal(data, &inputs); err != nil {
		t.Fatal(err)
	}
	type result struct {
		Decoded any    `json:"decoded"`
		Encoded string `json:"encoded"`
	}
	results := make([]result, len(inputs))
	for i, input := range inputs {
		wire, err := hex.DecodeString(input)
		if err != nil {
			t.Fatal(err)
		}
		reader := newReader(bytes.NewReader(wire))
		typ, body, err := reader.next()
		if err != nil {
			continue
		}
		if typ == TypeUse || typ == TypeResumed {
			if _, err := offsets(body); err != nil {
				continue
			}
		}
		// Avoid calling test helpers that fatal on malformed payloads.
		switch typ {
		case TypeData, TypeAck, TypeClose, TypeCloseAck, TypeReset:
			if _, _, _, err := readChanOffset(body); err != nil {
				continue
			}
		case TypePing:
			if len(body) < 8 {
				continue
			}
		case TypePong:
			if len(body) < 16 {
				continue
			}
		case TypePaths, TypeAttach:
			if !json.Valid(body) {
				continue
			}
		}
		decoded := decodeForTest(t, typ, body)
		var encoded []byte
		switch decoded["type"] {
		case "paths", "attach":
			value := decoded["paths"]
			if typ == TypeAttach {
				value = struct {
					Token any `json:"token"`
				}{decoded["token"]}
			}
			payload, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			encoded = frame(typ, payload)
		case "unknown":
			// The fixture helper writes a fixed example byte. Exercise arbitrary
			// unknown bodies through the node's framer instead.
			encoded = frame(typ, body)
		default:
			encoded = encodeForTest(t, decoded)
		}
		results[i] = result{decoded, hex.EncodeToString(encoded)}
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "reference.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
