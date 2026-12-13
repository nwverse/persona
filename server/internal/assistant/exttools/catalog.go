package exttools

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// CatalogDigest fingerprints the visible list before runtime-specific folding.
// Canonicalize raw schemas without rounding numeric constraints through float64.
func CatalogDigest(tools []proto.Tool) (string, error) {
	definitions := make([]string, 0, len(tools))
	for _, tool := range tools {
		var schema any
		if len(tool.InputSchema) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(tool.InputSchema))
			decoder.UseNumber()
			if err := decoder.Decode(&schema); err != nil {
				return "", err
			}
		}
		raw, err := json.Marshal(schema)
		if err != nil {
			return "", err
		}
		tool.InputSchema = raw
		definition, err := json.Marshal(tool)
		if err != nil {
			return "", err
		}
		definitions = append(definitions, string(definition))
	}
	slices.Sort(definitions)
	h := sha256.New()
	for _, definition := range definitions {
		h.Write([]byte(definition))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
