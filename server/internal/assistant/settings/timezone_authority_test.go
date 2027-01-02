package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ownerDevice marks r as the hub relays a request of the owner's own full device whose credential is id.
func ownerDevice(r *http.Request, id string) *http.Request {
	r.Header.Set(assistantwire.RoleHeader, "full")
	r.Header.Set(assistantwire.PersonHeader, "1")
	r.Header.Set(assistantwire.DeviceIDHeader, id)
	return r
}

// Only a standing device record behind the owner's own full device may change the zone; neither the relayed role nor
// the shape of the ID is enough, and a lookup that fails refuses for now.
func TestTimezoneAuthorityNeedsAStandingOwnerDevice(t *testing.T) {
	records := map[string]bool{"dev-owner": false, "dev-signed-out": true} // ID to revoked; an unknown ID has none
	lookup := func(_ context.Context, id string) (bool, error) {
		revoked, stored := records[id]
		return revoked || !stored, nil
	}
	broken := func(context.Context, string) (bool, error) { return false, errors.New("device records unavailable") }
	tests := []struct {
		name    string
		revoked func(context.Context, string) (bool, error)
		id      string
		change  func(http.Header)
		want    error
	}{
		{name: "owner device", revoked: lookup, id: "dev-owner"},
		{name: "readonly", revoked: lookup, id: "dev-owner", change: func(h http.Header) { h.Set(assistantwire.RoleHeader, "readonly") }, want: ErrTimezoneOwnerDevice},
		{name: "answer", revoked: lookup, id: "dev-owner", change: func(h http.Header) { h.Set(assistantwire.RoleHeader, "answer") }, want: ErrTimezoneOwnerDevice},
		{name: "no role", revoked: lookup, id: "dev-owner", change: func(h http.Header) { h.Del(assistantwire.RoleHeader) }, want: ErrTimezoneOwnerDevice},
		{name: "hub token or pairing code", revoked: lookup, id: "dev-owner", change: func(h http.Header) { h.Del(assistantwire.PersonHeader) }, want: ErrTimezoneOwnerDevice},
		{name: "extension", revoked: lookup, id: "dev-owner", change: func(h http.Header) { h.Set(assistantwire.ExtensionHeader, "ext-1") }, want: ErrTimezoneOwnerDevice},
		{name: "no device", revoked: lookup, id: " ", want: ErrTimezoneOwnerDevice},
		{name: "two devices", revoked: lookup, id: "dev-owner", change: func(h http.Header) { h.Add(assistantwire.DeviceIDHeader, "dev-signed-out") }, want: ErrTimezoneOwnerDevice},
		{name: "a second device in another spelling", revoked: lookup, id: "dev-owner", change: func(h http.Header) {
			h[strings.ToLower(assistantwire.DeviceIDHeader)] = []string{"dev-signed-out"}
		}, want: ErrTimezoneOwnerDevice},
		{name: "proxy assertion without a record", revoked: lookup, id: "proxy:trusted", want: ErrTimezoneOwnerDevice},
		{name: "signed out since admission", revoked: lookup, id: "dev-signed-out", want: ErrTimezoneOwnerDevice},
		{name: "records unavailable", revoked: broken, id: "dev-owner", want: ErrTimezoneUnverified},
		{name: "no lookup", id: "dev-owner", want: ErrTimezoneUnverified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := ownerDevice(httptest.NewRequest(http.MethodPut, "/", nil), tt.id)
			if tt.change != nil {
				tt.change(r.Header)
			}
			zone, rec := NewTimezoneAuthority(tt.revoked), httptest.NewRecorder()
			if err := zone.Check(r); !errors.Is(err, tt.want) {
				t.Fatalf("Check = %v, want %v", err, tt.want)
			}
			allowed := zone.Allow(rec, r)
			switch {
			case tt.want == nil:
				if !allowed || rec.Body.Len() != 0 {
					t.Fatalf("an allowed edit was answered %d %s", rec.Code, rec.Body)
				}
			case errors.Is(tt.want, ErrTimezoneOwnerDevice):
				if allowed || rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"`+CodeTimezoneOwnerDevice+`"`) {
					t.Fatalf("refusal = %t %d %s, want 403 %s", allowed, rec.Code, rec.Body, CodeTimezoneOwnerDevice)
				}
			default:
				if allowed || rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("refusal = %t %d %s, want 503", allowed, rec.Code, rec.Body)
				}
			}
		})
	}
}

func TestOnlyTimezoneNamesNothingElse(t *testing.T) {
	for body, want := range map[string]bool{
		`{}`:                               false,
		`{"timezone":"UTC"}`:               true,
		`{"Timezone_Picked":false}`:        true,
		`{"timezone":"UTC","notes":"hey"}`: false,
	} {
		fields := ProfileFields{}
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			t.Fatal(err)
		}
		if got := fields.OnlyTimezone(); got != want {
			t.Errorf("%s: OnlyTimezone = %t, want %t", body, got, want)
		}
	}
}
