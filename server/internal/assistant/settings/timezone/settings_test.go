package timezone

import (
	"encoding/json"
	"testing"
)

func TestADeviceSyncLeavesAPickedZone(t *testing.T) {
	var s Settings
	s.Apply(Named("UTC"))
	s.Apply(Named("Asia/Tokyo"))
	if s.Name() != "Asia/Tokyo" {
		t.Fatalf("a sync before any pick left %q", s.Name())
	}
	s.Pick("Asia/Shanghai")
	s.Apply(Named("UTC"))
	s.Apply(Settings{})
	if s.Name() != "Asia/Shanghai" {
		t.Fatalf("a sync replaced the picked zone with %q", s.Name())
	}
	follow := Named("UTC")
	follow.v.TimezonePicked = new(false)
	s.Apply(follow)
	s.Apply(Named("Asia/Tokyo"))
	if s.Name() != "Asia/Tokyo" {
		t.Fatalf("following the devices again left %q", s.Name())
	}
	if s.Pick(""); s != (Settings{}) {
		t.Fatalf("clearing the zone left %+v", s)
	}
	if Named("No/Such").Check() == nil || Named("UTC").Check() != nil || (Settings{}).Check() != nil {
		t.Fatal("Check does not tell a known zone from an unknown one")
	}
}

// Takes compares what would be saved: the zone and the three states of its selection mode.
func TestTakesSeesEverySavedDifference(t *testing.T) {
	parse := func(body string) (s Settings) {
		t.Helper()
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tt := range []struct {
		name, saved, patch string
		want               bool
	}{
		{"first report", `{}`, `{"timezone":"UTC"}`, true},
		{"repeated report", `{"timezone":"UTC"}`, `{"timezone":"UTC"}`, false},
		{"another zone", `{"timezone":"UTC"}`, `{"timezone":"Asia/Tokyo"}`, true},
		{"report against a picked zone", `{"timezone":"UTC","timezone_picked":true}`, `{"timezone":"Asia/Tokyo"}`, false},
		{"pinning the zone that was reported", `{"timezone":"UTC"}`, `{"timezone":"UTC","timezone_picked":true}`, true},
		{"pinning the zone that is followed", `{"timezone":"UTC","timezone_picked":false}`, `{"timezone":"UTC","timezone_picked":true}`, true},
		{"picking the picked zone again", `{"timezone":"UTC","timezone_picked":true}`, `{"timezone":"UTC","timezone_picked":true}`, false},
		{"following the devices again", `{"timezone":"UTC","timezone_picked":true}`, `{"timezone":"UTC","timezone_picked":false}`, true},
		{"following explicitly for the first time", `{"timezone":"UTC"}`, `{"timezone_picked":false}`, true},
		{"nothing named", `{"timezone":"UTC"}`, `{}`, false},
	} {
		saved, patch := parse(tt.saved), parse(tt.patch)
		if got := saved.Takes(patch); got != tt.want {
			t.Errorf("%s: Takes = %t, want %t", tt.name, got, tt.want)
		}
		if patch.Sent() != (tt.patch != `{}`) {
			t.Errorf("%s: Sent = %t", tt.name, patch.Sent())
		}
	}
}
