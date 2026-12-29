package rulebooks

import (
	"reflect"
	"testing"
)

func TestCallerRoleGrants(t *testing.T) {
	tests := []struct {
		name    string
		session string
		main    string
		leader  bool
		project string
		want    []string
	}{
		{name: "main", session: "main-1", main: "main-1", want: []string{"main"}},
		{name: "machine qualified main", session: "machine-a/main-1", main: "main-1", want: []string{"main"}},
		{name: "leader id and project", session: "lead-1", leader: true, project: "alpha",
			want: []string{"leader", "leader:lead-1", "leader:alpha"}},
		{name: "leader without project", session: "lead-1", leader: true,
			want: []string{"leader", "leader:lead-1"}},
		{name: "project equal to id is not duplicated", session: "alpha", leader: true, project: "alpha",
			want: []string{"leader", "leader:alpha"}},
		{name: "ordinary side conversation", session: "side-1", main: "main-1", project: "alpha", want: nil},
		{name: "empty identity", session: " ", main: "main-1", leader: true, project: "alpha", want: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := callerRoleGrants(tc.session, tc.main, tc.leader, tc.project)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("grants = %#v, want %#v", got, tc.want)
			}
		})
	}
}
