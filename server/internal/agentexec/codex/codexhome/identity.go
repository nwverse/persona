package codexhome

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/compat"
)

// ControlEndpoint is the default Unix control socket endpoint for home.
func ControlEndpoint(home string) string {
	if home == "" {
		return ""
	}
	return "unix://" + filepath.Join(home, "app-server-control", "app-server-control.sock")
}

// ResolvedEndpoint normalizes a process --listen endpoint; standalone CLIs, stdio app-servers and disabled listeners
// have no remote endpoint.
func ResolvedEndpoint(home, endpoint, control string) string {
	if endpoint == "" || endpoint == "stdio://" || endpoint == "off" {
		return ""
	}
	if endpoint == "unix://" {
		return control
	}
	return endpoint
}

// SourceID keeps the legacy home's raw thread ids and gives every other home a stable opaque id.
func SourceID(home, raw, legacy string) string {
	if home == legacy {
		return raw
	}
	h := sha256.Sum256([]byte(compat.CodexHashPrefix() + home + "\x00" + raw))
	return "c0de-" + hex.EncodeToString(h[:16])
}
