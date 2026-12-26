package herdr

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestBlockedSessionsDiskCleanAndTrim(t *testing.T) {
	blocked, ids := CleanBlockedDisk(BlockedSessionsDisk{
		Blocked: []string{" build ", "agent", "build", "bad:name", ""},
		Sessions: map[string]string{
			"s1": " agent ",
			"s2": "bad:name",
			"":   "agent",
		},
	})
	if !slices.Equal(blocked, []string{"build", "agent"}) {
		t.Fatalf("blocked = %v, want [build agent]", blocked)
	}
	if len(ids) != 1 || ids["s1"] != "agent" {
		t.Fatalf("ids = %v, want map[s1:agent]", ids)
	}

	m := make(map[string]string, maxBlockedIDs+50)
	for i := range maxBlockedIDs + 50 {
		m[fmt.Sprintf("sid-%d", i)] = "agent"
	}
	TrimBlockedIDs(m)
	if len(m) != maxBlockedIDs {
		t.Fatalf("trimmed len = %d, want %d", len(m), maxBlockedIDs)
	}
}

func TestFilterNamedSessionsExcludesDefaultOwnAndInvalid(t *testing.T) {
	isOwn := func(name string) bool { return strings.HasPrefix(name, "persona-") }
	got := FilterNamedSessions([]NamedSessionInfo{
		{Name: "default", Default: true, Running: true},
		{Name: "persona-1234", Running: true},
		{Name: "bad:name", Running: true},
		{Name: "review", Running: false},
		{Name: " build ", Running: true},
	}, isOwn)
	want := []NamedSession{
		{Name: "build", Running: true},
		{Name: "review", Running: false},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("FilterNamedSessions = %+v, want %+v", got, want)
	}
}
