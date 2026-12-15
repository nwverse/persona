package shellread

import "testing"

func TestStaticDispatch(t *testing.T) {
	for _, s := range []string{"./tool --help", "/tmp/x --help", "~/bin/run --version", "tool --help > out", "tool --help $(touch x)", "tool $FLAGS", "cat x &", "(ls)", "while true;do ls;done", "LANG=x bash -c 'echo hi' > out", "PATH=x cat x", "f(){ ls; }", "tool <input"} {
		if Static(s) {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"LANG=C LC_ALL=C NO_COLOR=1 tool help status", "TZ=UTC CLICOLOR=0 grep x | head -n 1"} {
		if !Static(s) {
			t.Errorf("rejected %q", s)
		}
	}
}
func TestMetadataShapes(t *testing.T) {
	for want, lines := range map[bool][]string{true: {"tool --version", "tool -V", "tool a b c --help", "tool a -h", "tool help a b", "python3 --help"}, false: {"shutdown -h", "halt -h", "reboot --version", "kill -h", "sudo --help", "sh -c id", "env --help", "python3 help run", "node -h", "op --help", "git help checkout", "tool help a b c", "tool --help extra", "ls -h", "sort -h", "df -h"}} {
		for _, line := range lines {
			w, ok := SplitStatic(line)
			if !ok || MetadataQuery(w[0]) != want {
				t.Errorf("%s want %t", line, want)
			}
		}
	}
}
