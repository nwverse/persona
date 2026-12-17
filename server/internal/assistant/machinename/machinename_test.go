package machinename

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestFindByIDNameAndSSHAlias(t *testing.T) {
	devices := []assistantwire.Device{
		{ID: "dev-alpha", Name: "alpha-box", SSHHost: "alpha-alias"},
		{ID: "dev-beta", Name: "beta-box"},
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"dev-alpha", "dev-alpha"},
		{" alpha-box ", "dev-alpha"},
		{"ALPHA-BOX", "dev-alpha"},
		{"alpha-alias", "dev-alpha"},
		{"Beta-Box", "dev-beta"},
	} {
		got, ok := Find(devices, tc.query)
		if !ok || got.ID != tc.want {
			t.Errorf("Find(%q) = %q, %v; want %q", tc.query, got.ID, ok, tc.want)
		}
	}
	for _, query := range []string{"", "  ", "gamma-box", "dev-gamma"} {
		if got, ok := Find(devices, query); ok {
			t.Errorf("Find(%q) unexpectedly matched %q", query, got.ID)
		}
	}
}

func TestCandidatesNameAndID(t *testing.T) {
	got := Candidates([]assistantwire.Device{
		{ID: "dev-alpha", Name: "alpha-box"},
		{ID: "dev-beta", Name: "dev-beta"},
		{ID: "dev-gamma"},
		{Name: "ignored-without-id"},
	})
	want := []string{"alpha-box (dev-alpha)", "dev-beta", "dev-gamma"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Candidates = %v, want %v", got, want)
	}
	if len(Candidates(nil)) != 0 {
		t.Fatal("no devices should have no candidates")
	}
}
