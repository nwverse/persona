package tools

import "testing"

func TestScheduleCLIAllowlist(t *testing.T) {
	var prepared Preparations
	cwd := t.TempDir()
	for _, name := range []string{"schedule_routine", "schedule_followup"} {
		if !prepared.MayCall(cwd, name) {
			t.Fatalf("%s unavailable to verified assistant", name)
		}
	}
	for _, name := range []string{"schedule_delete", "schedule_routine_extra", "phone_contacts", "example_list"} {
		if prepared.MayCall(cwd, name) {
			t.Fatalf("unexpected tool allowed: %s", name)
		}
	}
}
