package cookiesync

// Storage-state validation and capability gating for the explicit remote-profile storage-state route and
// include_storage clear calls. The pure rules live in internal/browsercookies; this package exposes the manager-side
// quota constants, the capability gate and the value-free audit note.

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/browsercookies"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxStorageStateBody bounds one storage-state import request body.
	MaxStorageStateBody = browsercookies.MaxStorageStateBody
	// MaxStorageStateOrigins bounds origins in one storage-state import.
	MaxStorageStateOrigins = browsercookies.MaxStorageStateOrigins
	// MaxLocalStorageKeys bounds localStorage entries in one origin.
	MaxLocalStorageKeys = browsercookies.MaxLocalStorageKeys
	// MaxLocalStorageOriginBytes bounds the UTF-8 bytes of all localStorage names and values in one origin.
	MaxLocalStorageOriginBytes = browsercookies.MaxLocalStorageOriginBytes
)

// ErrStorageStateCapabilityUnsupported reports a storage-state import or include_storage clear sent to a node
// that does not advertise nodeproto.RemoteBrowserStorageStateV1.
var ErrStorageStateCapabilityUnsupported = errors.New("node does not advertise remote_browser_storage_state_v1")

// CheckStorageStateCapability rejects storage-state operations when the target node lacks
// remote_browser_storage_state_v1.
func CheckStorageStateCapability(capable bool) error {
	if !capable {
		return ErrStorageStateCapabilityUnsupported
	}
	return nil
}

// ValidateStorageState validates a Playwright-compatible storage-state payload with the shared pure rules and
// returns its canonical form.
func ValidateStorageState(in proto.BrowserStorageState) (proto.BrowserStorageState, error) {
	return browsercookies.ValidateStorageState(in)
}

// SitesNote formats site names for a value-free audit line: sorted, at most 10, then how many more.
func SitesNote(sites []string) string {
	seen := map[string]bool{}
	for _, s := range sites {
		if s = strings.TrimSpace(s); s != "" {
			seen[s] = true
		}
	}
	list := make([]string, 0, len(seen))
	for s := range seen {
		list = append(list, s)
	}
	sort.Strings(list)
	if len(list) > 10 {
		return strings.Join(list[:10], ",") + fmt.Sprintf(" +%d", len(list)-10)
	}
	return strings.Join(list, ",")
}
