package readonlyguard

import "testing"

func TestGateVerdict(t *testing.T) {
	root := t.TempDir()
	for _, allow := range []bool{true, false} {
		v := Evaluate("Bash", []byte(`{"command":"example --help"}`), root, func(cmd string, args []string, cwd string) (bool, bool) { return cmd == "example", allow })
		if v.Allowed != allow || !allow && (v.Subject != "example" || v.Code != "deny_gate_not_readonly") {
			t.Fatal(v)
		}
	}
	v := Evaluate("Bash", []byte(`{"command":"cat .env"}`), root, nil)
	if v.Code != "deny_protected_path" || v.Subject != "cat" {
		t.Fatal(v)
	}
}
