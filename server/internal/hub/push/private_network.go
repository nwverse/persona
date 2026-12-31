package push

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Background pushes require a device key. Alerts without a key carry only the fallback.
var errNoPushKey = errors.New("office network mode: the phone registered no push key, so a background push is not sent")

// APNs sees the localized fallback; the device decrypts the sealed payload.
func (p *Pusher) sealedDirect(d Device, pushType string, payload map[string]any) ([]byte, error) {
	var sealed string
	if d.PushKey != "" {
		var err error
		sealed, err = p.sealFor(d, payload)
		if err != nil {
			return nil, fmt.Errorf("seal: %w", err)
		}
	}
	var out map[string]any
	switch pushType {
	case "background":
		if sealed == "" {
			return nil, errNoPushKey
		}
		out = map[string]any{"aps": map[string]any{"content-available": 1}}
	default:
		l := p.langOf(d)
		out = map[string]any{"aps": map[string]any{
			"alert":           map[string]any{"title": "Persona", "body": i18n.T(l, "push.sealed_fallback")},
			"mutable-content": 1, "sound": "default",
		}}
	}
	if sealed != "" {
		out["e"] = sealed
	}
	return json.Marshal(out)
}
