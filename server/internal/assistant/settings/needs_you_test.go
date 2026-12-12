package settings_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

func TestNeedsYouControlsDefaultOff(t *testing.T) {
	if settings.Enabled(nil) || settings.Enabled(new(false)) || settings.TTLHours(nil) != 0 || settings.TTLHours(new(0)) != 0 {
		t.Fatal("missing or disabled controls changed legacy settings")
	}
	if !settings.Enabled(new(true)) {
		t.Fatal("explicit opt in ignored")
	}
}
func TestAskTodoTTLBoundsReturnBadRequest(t *testing.T) {
	for _, hours := range []int{-1, 0, 1, 48, 720, 721} {
		t.Run(fmt.Sprint(hours), func(t *testing.T) {
			w := httptest.NewRecorder()
			err := settings.ValidateAskTTL(new(hours))
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			want := http.StatusOK
			if hours < 0 || hours > 720 {
				want = http.StatusBadRequest
			}
			if w.Code != want || settings.TTLHours(new(hours)) != hours {
				t.Fatalf("hours=%d HTTP %d want %d", hours, w.Code, want)
			}
		})
	}
	if err := settings.ValidateAskTTL(nil); err != nil {
		t.Fatal(err)
	}
}
