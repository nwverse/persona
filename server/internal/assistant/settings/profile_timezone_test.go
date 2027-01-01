package settings

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

func TestTimezoneProfileAuthorization(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		for _, body := range []string{`{"timezone":"UTC"}`, `{"TimeZone_Picked":false,"notes":"sample"}`, `{"timezone":null}`} {
			for _, kind := range []string{"owner", "missing", "pair", "anonymous", "readonly", "extension", "duplicate"} {
				r := httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(body))
				r.Header.Set(assistantwire.RoleHeader, "full")
				r.Header.Set(assistantwire.PersonHeader, "1")
				r.Header.Set(assistantwire.DeviceIDHeader, "device")
				switch kind {
				case "missing":
					r.Header.Del(assistantwire.RoleHeader)
				case "pair":
					r.Header.Del(assistantwire.PersonHeader)
				case "anonymous":
					r.Header.Del(assistantwire.DeviceIDHeader)
				case "readonly":
					r.Header.Set(assistantwire.RoleHeader, "readonly")
				case "extension":
					r.Header.Set(assistantwire.ExtensionHeader, "example")
				case "duplicate":
					r.Header.Add(assistantwire.PersonHeader, "1")
				}
				w := httptest.NewRecorder()
				var zone timezone.Settings
				_, fields, _, ok := ReadProfilePatch(w, r, &struct{}{}, []settingshape.Segment{&zone})
				if kind == "owner" {
					if !ok || fields.OnlyTimezone() == fields.Has("notes") {
						t.Fatalf("unexpected field routing for %s %s", method, body)
					}
				} else if ok || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), CodeTimezoneOwner) || zone.Name() != "" {
					t.Fatalf("%s %s %s: %d %s", method, body, kind, w.Code, w.Body)
				}
			}
		}
	}
}

func TestTimezoneTemplatePreflight(t *testing.T) {
	h := &fakeTemplateHost{values: map[string]bool{"sample": false}}
	code, _ := callTemplateRoute(t, h, `{"settings":[{"key":"sample","value":true},{"key":"assistant.timezone","value":"UTC"}]}`, "full")
	if code != http.StatusForbidden || h.values["sample"] {
		t.Fatalf("unauthorized template returned %d with values %v", code, h.values)
	}
}

func TestTimezoneConcurrentSync(t *testing.T) {
	var zone timezone.Settings
	var mu sync.Mutex
	var writes int
	var notices atomic.Int32
	update := func(_ context.Context, apply func(*timezone.Settings) error, check func(timezone.Settings) error) (timezone.Settings, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := check(zone); err != nil {
			return zone, err
		}
		writes++
		return zone, apply(&zone)
	}
	put := func(patch timezone.Settings) {
		err := PutTimezone(t.Context(), patch, update, func(z *timezone.Settings) *timezone.Settings { return z },
			func(context.Context) { notices.Add(1) })
		if err != nil {
			t.Error(err)
		}
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() { put(timezone.Named("UTC")) })
	}
	wg.Wait()
	var pin, follow timezone.Settings
	pin.Pick("UTC")
	put(pin)
	put(pin)
	put(timezone.Named("Europe/Berlin"))
	if zone.Name() != "UTC" || writes != 2 || notices.Load() != 2 {
		t.Fatalf("pinned %s: writes %d, notifications %d", zone.Name(), writes, notices.Load())
	}
	if err := json.Unmarshal([]byte(`{"timezone_picked":false}`), &follow); err != nil {
		t.Fatal(err)
	}
	put(follow)
	put(follow)
	put(timezone.Named("Europe/Berlin"))
	if zone.Name() != "Europe/Berlin" || writes != 4 || notices.Load() != 4 {
		t.Fatalf("following %s: writes %d, notifications %d", zone.Name(), writes, notices.Load())
	}
}
