package meetings

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// db.SealedSettings lists meetings.bookings as a literal so internal/db does not import meetingwire.
// Verify the key, shape (list), and sealed fields match both meetingwire and the persisted booking struct.
func TestBookingSealedFieldsMatchDB(t *testing.T) {
	raw, err := json.Marshal(booking{Kind: kindBooking, ID: "b1", PasscodeEnc: "sealed:x"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, f := range meetingwire.SealedBookingFields {
		if _, ok := fields[f]; !ok {
			t.Errorf("sealed field %q is not a JSON key of booking: %s", f, raw)
		}
	}
	if bookingsKey != meetingwire.SettingBookings {
		t.Fatalf("bookings are kept under %q, want %q", bookingsKey, meetingwire.SettingBookings)
	}
	i := slices.IndexFunc(db.SealedSettings(), func(s db.SealedSetting) bool {
		return s.Key == meetingwire.SettingBookings
	})
	if i < 0 || !db.SealedSettings()[i].List {
		t.Fatalf("%s is not a list in db.SealedSettings", meetingwire.SettingBookings)
	}
	if !slices.Equal(db.SealedSettings()[i].Fields, meetingwire.SealedBookingFields) {
		t.Fatalf("%s fields in db.SealedSettings = %v, want %v",
			meetingwire.SettingBookings, db.SealedSettings()[i].Fields, meetingwire.SealedBookingFields)
	}
}
