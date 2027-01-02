package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// headerLine is one relayed header as sent. The model reads the list; the code under test reads the http.Header.
type headerLine struct{ name, value string }

// zoneRecord is a synthetic device record as the hub stores it. Its role reaches the manager as the role header.
type zoneRecord struct {
	role    string
	revoked bool
	expires time.Duration // from now; 0 never
}

// TestRapidTimezoneAuthorityMatchesModel sends arbitrary relayed headers over arbitrary device records, which may
// change while the credential is checked, and compares every answer with a model written from the rule: one full role,
// one person mark, no extension and one device ID, whose record stands at the moment of the check.
func TestRapidTimezoneAuthorityMatchesModel(t *testing.T) {
	now := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	ids := []string{"dev-a", "dev-b", "proxy:trusted", "dev-unknown"}
	spelled := func(rt *rapid.T, name string) string {
		return rapid.SampledFrom([]string{name, strings.ToLower(name), strings.ToUpper(name)}).Draw(rt, "spelling")
	}
	rapid.Check(t, func(rt *rapid.T) {
		records := map[string]zoneRecord{}
		for _, id := range ids[:2] { // the others never have one
			if rapid.IntRange(0, 4).Draw(rt, "stored") > 0 {
				records[id] = zoneRecord{
					role:    rapid.SampledFrom([]string{"full", "full", "full", "readonly", "answer", "scoped"}).Draw(rt, "role"),
					revoked: rapid.IntRange(0, 4).Draw(rt, "revoked") == 0,
					expires: rapid.SampledFrom([]time.Duration{0, 0, time.Hour, -time.Hour}).Draw(rt, "expires"),
				}
			}
		}
		// What the hub relays for a device, then up to three departures from it.
		id := rapid.SampledFrom(append([]string{"dev-a", "dev-a"}, ids...)).Draw(rt, "id")
		role := "full"
		if rec, ok := records[id]; ok {
			role = rec.role
		}
		lines := []headerLine{{assistantwire.RoleHeader, role}, {assistantwire.PersonHeader, "1"}, {assistantwire.DeviceIDHeader, id}}
		for range rapid.IntRange(0, 3).Draw(rt, "departures") {
			if len(lines) > 0 && rapid.Bool().Draw(rt, "drop") {
				i := rapid.IntRange(0, len(lines)-1).Draw(rt, "dropped")
				lines = slices.Delete(lines, i, i+1)
				continue
			}
			name := rapid.SampledFrom([]string{assistantwire.RoleHeader, assistantwire.PersonHeader, assistantwire.DeviceIDHeader, assistantwire.ExtensionHeader}).Draw(rt, "name")
			value := rapid.SampledFrom([]string{"", " ", "1", "0", "full", " full ", "readonly", "ext-1", "dev-a", "dev-b"}).Draw(rt, "value")
			lines = append(lines, headerLine{spelled(rt, name), value})
		}
		unavailable := rapid.IntRange(0, 5).Draw(rt, "records unavailable") == 0
		replaced := rapid.IntRange(0, 5).Draw(rt, "signed out during the check") == 0
		noLookup := rapid.IntRange(0, 9).Draw(rt, "no lookup") == 0

		// The model.
		var roles, persons, devices []string
		extension := false
		for _, l := range lines {
			switch strings.ToLower(l.name) {
			case strings.ToLower(assistantwire.RoleHeader):
				roles = append(roles, strings.TrimSpace(l.value))
			case strings.ToLower(assistantwire.PersonHeader):
				persons = append(persons, strings.TrimSpace(l.value))
			case strings.ToLower(assistantwire.DeviceIDHeader):
				devices = append(devices, l.value)
			case strings.ToLower(assistantwire.ExtensionHeader):
				extension = extension || strings.TrimSpace(l.value) != ""
			}
		}
		relayed := slices.Equal(roles, []string{"full"}) && slices.Equal(persons, []string{"1"}) && !extension &&
			len(devices) == 1 && strings.TrimSpace(devices[0]) != ""
		stands := false
		if relayed {
			rec, ok := records[devices[0]]
			stands = ok && !rec.revoked && !replaced && rec.expires >= 0
		}
		wantStatus, wantCode, want := http.StatusOK, "", error(nil)
		switch {
		case !relayed, !noLookup && !unavailable && !stands:
			wantStatus, wantCode, want = http.StatusForbidden, CodeTimezoneOwnerDevice, ErrTimezoneOwnerDevice
		case noLookup, unavailable:
			wantStatus, want = http.StatusServiceUnavailable, ErrTimezoneUnverified
		}

		// The code under test, with the records answered as the hub answers them.
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", nil)
		for _, l := range lines {
			r.Header[l.name] = append(r.Header[l.name], l.value)
		}
		var asked []string
		lookup := func(_ context.Context, id string) (bool, error) {
			asked = append(asked, id)
			if unavailable {
				return false, errors.New("device records unavailable")
			}
			rec, ok := records[id]
			if ok && replaced {
				rec.revoked = true
			}
			return !ok || rec.revoked || rec.expires != 0 && !now.Before(now.Add(rec.expires)), nil
		}
		if noLookup {
			lookup = nil
		}
		zone, w := NewTimezoneAuthority(lookup), httptest.NewRecorder()
		if err := zone.Check(r); !errors.Is(err, want) {
			rt.Fatalf("%v over %v: Check = %v, want %v", lines, records, err, want)
		}
		if relayed && !noLookup != slices.Equal(asked, devices) || !relayed && len(asked) != 0 {
			rt.Fatalf("%v: asked the records about %q", lines, asked)
		}
		if allowed := zone.Allow(w, r); allowed != (want == nil) || w.Code != wantStatus || allowed && w.Body.Len() != 0 {
			rt.Fatalf("%v: Allow = %t %d %s, want %d", lines, allowed, w.Code, w.Body, wantStatus)
		}
		if wantCode != "" {
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Code != wantCode {
				rt.Fatalf("%v: refusal %s (%v), want code %s", lines, w.Body, err, wantCode)
			}
		}
	})
}
