package host

import (
	"strings"
	"testing"
)

// TestLaunchEnvForcesPythonNoBytecode keeps Python from writing __pycache__ into the installed package
// directory, whose whole contents are fingerprinted for rollback. The value is forced after every merge so the
// inherited environment, the manifest's runtime.env, StartEnv and the sandbox wrapper cannot clear or override it.
func TestLaunchEnvForcesPythonNoBytecode(t *testing.T) {
	for _, clean := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			base  []string
			env   []string
			start []string
			wrap  []string
		}{
			{name: "default"},
			{name: "host value 0 overridden", base: []string{"PYTHONDONTWRITEBYTECODE=0"}},
			{name: "host empty value overridden", base: []string{"PYTHONDONTWRITEBYTECODE="}},
			{name: "plugin config 0 overridden", env: []string{"PYTHONDONTWRITEBYTECODE=0"}},
			{name: "plugin config empty overridden", env: []string{"PYTHONDONTWRITEBYTECODE="}},
			{name: "start env overridden", start: []string{"PYTHONDONTWRITEBYTECODE=0"}},
			{name: "wrapper env overridden", wrap: []string{"PYTHONDONTWRITEBYTECODE=0"}},
			{
				name:  "every source tries to override",
				base:  []string{"PYTHONDONTWRITEBYTECODE=0", "PATH=/usr/bin"},
				env:   []string{"PYTHONDONTWRITEBYTECODE="},
				start: []string{"PYTHONDONTWRITEBYTECODE=0"},
				wrap:  []string{"PYTHONDONTWRITEBYTECODE=0"},
			},
		} {
			t.Run(tc.name+"/"+map[bool]string{true: "clean", false: "full"}[clean], func(t *testing.T) {
				s := Spec{CleanEnv: clean, Env: tc.env}
				if tc.start != nil {
					s.StartEnv = func() []string { return tc.start }
				}
				got := s.launchEnv(tc.base, tc.wrap, func() int64 { return 0 })
				values := sandboxTestEnvValues(got)
				if values[pythonNoBytecodeEnv] != "1" {
					t.Fatalf("%s = %q, want 1; env=%q", pythonNoBytecodeEnv, values[pythonNoBytecodeEnv], got)
				}
				count := 0
				for _, entry := range got {
					if key, _, ok := strings.Cut(entry, "="); ok && key == pythonNoBytecodeEnv {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("%s entries = %d, want exactly one: %q", pythonNoBytecodeEnv, count, got)
				}
			})
		}
	}
}
