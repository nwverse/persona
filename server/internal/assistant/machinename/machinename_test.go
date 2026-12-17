package machinename

import (
	"errors"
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

func TestResolveRefusesAmbiguousName(t *testing.T) {
	devices := []assistantwire.Device{
		{ID: "dev-alpha", Name: "shared-box"},
		{ID: "dev-beta", Name: "SHARED-BOX"},
	}
	_, matches, err := Resolve(devices, "shared-box")
	if !errors.Is(err, ErrAmbiguous) || len(matches) != 2 {
		t.Fatalf("duplicate display name: err=%v matches=%v", err, matches)
	}
	if _, ok := Find(devices, "shared-box"); ok {
		t.Fatal("Find silently chose one of two same-named machines")
	}
}

func TestResolveNameWinsOverAnotherMachinesAlias(t *testing.T) {
	devices := []assistantwire.Device{
		{ID: "dev-beta", Name: "beta-box", SSHHost: "alpha-box"},
		{ID: "dev-alpha", Name: "alpha-box", SSHHost: "shared-alias"},
	}
	got, _, err := Resolve(devices, "alpha-box")
	if err != nil || got.ID != "dev-alpha" {
		t.Fatalf("display name did not take precedence: %q, %v", got.ID, err)
	}
}

func TestResolveRefusesAmbiguousAlias(t *testing.T) {
	devices := []assistantwire.Device{
		{ID: "dev-alpha", Name: "alpha-box", SSHHost: "shared-alias"},
		{ID: "dev-beta", Name: "beta-box", SSHHost: "SHARED-ALIAS"},
	}
	_, matches, err := Resolve(devices, "shared-alias")
	if !errors.Is(err, ErrAmbiguous) || len(matches) != 2 {
		t.Fatalf("duplicate ssh alias: err=%v matches=%v", err, matches)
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
