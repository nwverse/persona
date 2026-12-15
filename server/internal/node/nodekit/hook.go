package nodekit

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// StopSignature identifies the same final reply across repeated Stop hooks.
func StopSignature(reply string) string {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(reply))
	return hex.EncodeToString(sum[:8])
}
