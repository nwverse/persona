package codexgoal

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// stableHash returns a short deterministic digest of ordered parts. The join is
// length-safe enough for generation identities, which never contain the NUL
// separator used here.
func stableHash(parts []string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}
