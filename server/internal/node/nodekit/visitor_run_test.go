package nodekit

import "testing"

func TestTyped(t *testing.T) {
	quote := func(s string) string { return "<" + s + ">" }
	front := ""
	if keepsVisitors {
		front = "</bin/personad> <visitor-run> <v> <--> "
	}
	for command, want := range map[string]string{"pi": front + "pi", "pi --approve": front + "pi --approve", "pi-mine --approve": "pi-mine --approve"} {
		if got := VisitorTyped("/bin/personad", "v", command, "pi", quote); got != want {
			t.Errorf("%q is typed as %q, want %q", command, got, want)
		}
	}
	if got := VisitorTyped("", "v", "pi", "pi", quote); got != "pi" {
		t.Errorf("without personad: %q", got)
	}
}
