package push

import (
	"encoding/json"
	"testing"
	"time"
)

// A window stored before it was checked comes back off.
func TestQuietHoursStoredBadWindowIsOff(t *testing.T) {
	p := DecodePrefs(json.RawMessage(`{"quiet":{"enabled":true,"start":"late","end":"07:00"}}`))
	requireThat(t, p.Quiet == (QuietHours{}), "quiet = %+v", p.Quiet)
	off := QuietHours{Start: "00:00", End: "23:59"}
	requireThat(t, !off.activeAt(time.Now(), time.UTC) && off.validate() == nil && (QuietHours{}).validate() == nil && (QuietHours{Enabled: true}).validate() != nil, "a window that is off, unset or without times")
}
