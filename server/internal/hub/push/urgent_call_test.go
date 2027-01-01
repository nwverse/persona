package push

import "testing"

const callVoIPToken = "f0e1d2c3b4a59687f0e1d2c3b4a59687"

// TestRegisterCleansCallFields: a token that is not one is dropped with its grant, and a grant clears the error.
func TestRegisterCleansCallFields(t *testing.T) {
	for _, c := range []struct {
		in, want Device
	}{
		{Device{VoIPToken: "not hex", VoIPGrant: "g"}, Device{}},
		{Device{VoIPGrant: "g", VoIPError: "x"}, Device{VoIPError: "x"}}, // a grant with no token goes; the reason stays
		{Device{VoIPToken: callVoIPToken, VoIPGrant: "g", VoIPError: "403 topic not served"}, Device{VoIPToken: callVoIPToken, VoIPGrant: "g"}},
		{Device{VoIPToken: callVoIPToken, VoIPError: "403 topic   not served"}, Device{VoIPToken: callVoIPToken, VoIPError: "403 topic not served"}},
	} {
		d := c.in
		cleanVoIP(&d)
		if d.VoIPToken != c.want.VoIPToken || d.VoIPGrant != c.want.VoIPGrant || d.VoIPError != c.want.VoIPError {
			t.Errorf("cleanVoIP(%+v) = %+v", c.in, d)
		}
	}
}

// TestCallRoute: the way a phone is rung, and why not.
func TestCallRoute(t *testing.T) {
	h := newDesk(t)
	p := h.push
	for _, c := range []struct {
		d            Device
		route, cause string
	}{
		{Device{}, RouteNone, ReasonNoToken},
		{Device{VoIPToken: callVoIPToken, VoIPError: "403 topic not served by this relay", RelayURL: "https://relay.example", RelayGrant: "normal"}, RouteNone, ReasonRelayFail},
		{Device{VoIPToken: callVoIPToken}, RouteNone, ReasonNoRelay},
		// A URL kept only to name a refused normal registration is not a usable call route.
		{Device{VoIPToken: callVoIPToken, RelayError: "403 topic not served", RelayURL: "https://relay.example", VoIPGrant: "voip"}, RouteNone, ReasonNoRelay},
		{Device{VoIPToken: callVoIPToken, RelayError: "403 topic not served", RelayURL: "https://relay.example", VoIPGrant: "voip", PushKey: "k"}, RouteNone, ReasonNoRelay},
		{Device{VoIPToken: callVoIPToken, RelayURL: "https://relay.example", RelayGrant: "normal", VoIPGrant: "g"}, RouteNone, ReasonRelayFail}, // no push key
		{Device{VoIPToken: callVoIPToken, RelayURL: "https://relay.example", RelayGrant: "normal", VoIPGrant: "g", PushKey: "k"}, RouteRelay, ""},
	} {
		if got := p.callRouteOf(c.d); got.Route != c.route || got.Reason != c.cause {
			t.Errorf("callRouteOf(%+v) = %+v, want %s %s", c.d, got, c.route, c.cause)
		}
	}
}
