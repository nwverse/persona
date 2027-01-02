package push

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/pushcrypto"
	"github.com/nwverse/persona/server/internal/relayproto"
)

// A push in office network mode carries nothing APNs can read: the fallback alert and the payload sealed to the phone,
// which opens to what the hub built; a phone without a key gets the fallback only, and no background push.
func TestSealedDirectPush(t *testing.T) {
	p := newPusher(nil, t.Logf)
	p.privateOnly = true
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	requireNoError(t, err)
	d := Device{DeviceID: "phone", Name: "phone", APNSToken: "aa", PushKey: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())}
	payload := map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "Deploy approval", "body": "rm -rf build/"},
		"category": "INTERACTION_PERMISSION", "thread-id": "session-1"}, "session_id": "session-1"}
	body, err := p.sealedDirect(d, "alert", payload)
	requireNoError(t, err)
	for _, secret := range []string{"Deploy approval", "rm -rf", "INTERACTION_PERMISSION", "session-1"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("APNs body carries %q: %s", secret, body)
		}
	}
	var out struct {
		APS map[string]any `json:"aps"`
		E   string         `json:"e"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.E == "" || out.APS["mutable-content"] != float64(1) {
		t.Fatalf("envelope %s (%v)", body, err)
	}
	raw, _ := base64.StdEncoding.DecodeString(out.E)
	plain, err := pushcrypto.Open(priv, raw)
	if err != nil || !strings.Contains(string(plain), "Deploy approval") || !strings.Contains(string(plain), `"iat"`) {
		t.Fatalf("opened %s (%v)", plain, err)
	}
	if body, err := p.sealedDirect(d, "background", map[string]any{"persona_wake": "x"}); err != nil || !strings.Contains(string(body), "content-available") {
		t.Fatalf("background %s (%v)", body, err)
	}

	keyless := Device{DeviceID: "old", Name: "old", APNSToken: "bb"}
	body, err = p.sealedDirect(keyless, "alert", payload)
	if err != nil || strings.Contains(string(body), "Deploy approval") || strings.Contains(string(body), `"e"`) {
		t.Fatalf("keyless alert %s (%v)", body, err)
	}
	if _, err := p.sealedDirect(keyless, "background", payload); !errors.Is(err, errNoPushKey) {
		t.Fatalf("keyless background: %v", err)
	}
}

// Office network mode never posts to a relay, whatever the phone registered, and pushes no Live Activity.
func TestPrivateNetworkOnlyNoRelay(t *testing.T) {
	p := newPusher(nil, t.Logf)
	p.privateOnly = true
	d := Device{DeviceID: "phone", APNSToken: "aa", RelayURL: "https://relay.example.com/relay", RelayGrant: "g", PushKey: "k", VoIPToken: "cc", VoIPGrant: "v"}
	if p.relayed(d) || p.Reachable(d) || p.callable(d) {
		t.Fatalf("relayed %v reachable %v callable %v", p.relayed(d), p.Reachable(d), p.callable(d))
	}
	if _, _, err := p.postRelayOnce(d, relayproto.PushRequest{Type: "alert"}); !errors.Is(err, errRelayOff) {
		t.Fatalf("post to relay: %v", err)
	}
	if _, err := p.renewGrant(d); !errors.Is(err, errRelayOff) {
		t.Fatalf("renew grant: %v", err)
	}
	var got Result = -1
	<-p.SendLiveActivityThen(d, "dd", map[string]any{"aps": map[string]any{}}, "10", func() {}, func(r Result) { got = r })
	requireEqual(t, got, ResultRefused, "live activity outcome")
}
