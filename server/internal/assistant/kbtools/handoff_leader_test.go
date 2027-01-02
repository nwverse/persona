package kbtools

import (
	"context"
	"testing"
)

func TestHandoffLeaderAllows(t *testing.T) {
	live := handoffLeader(func(context.Context) string { return "orchard" })
	for _, tc := range []struct {
		name      string
		unchanged bool
		required  bool
		cross     bool
		explicit  string
		saved     string
		resolved  string
		want      bool
	}{
		{"unchanged false denies even cross project", false, false, true, "", "", "", false},
		{"cross project without source or saved project allows", true, false, true, "", "", "", true},
		{"explicit source keeps old grant", true, false, false, "main", "", "", true},
		{"saved project keeps old grant", true, false, false, "", "orchard", "", true},
		{"neither source nor saved denies without cross project", true, false, false, "", "", "", false},
		{"direction required matching binding allows", true, true, true, "", "", "orchard", true},
		{"direction required mismatch denies", true, true, true, "", "", "other", false},
		{"direction required empty denies", true, true, false, "main", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := live.Allows(context.Background(), tc.unchanged, tc.required, tc.cross, tc.explicit, tc.saved, tc.resolved); got != tc.want {
				t.Fatalf("Allows=%v want %v", got, tc.want)
			}
		})
	}
}
