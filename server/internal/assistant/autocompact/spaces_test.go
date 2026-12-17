package autocompact

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestRegisteredSpaces(t *testing.T) {
	rows := []db.SpaceConversation{
		{MachineID: "local", SessionID: "active", Space: "open"},
		{MachineID: "remote", SessionID: "other", Space: "open"},
		{MachineID: "local", SessionID: "hidden", Space: "private"},
		{MachineID: "local", SessionID: "past", Space: "open", Archived: true},
		{MachineID: "local", SessionID: "gone", Space: "open", Deleted: true},
	}
	for _, target := range []string{"", "active", "hidden"} {
		got := Spaces(rows, target, func(m string) bool { return m == "local" }, func(s string) bool { return s == "open" })
		want := []string{"active"}
		if target == "hidden" {
			want = nil
		}
		if !slices.Equal(got, want) {
			t.Fatal(target, got)
		}
	}
}
