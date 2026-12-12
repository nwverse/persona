package builtinext

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestStandardExtensions(t *testing.T) {
	previous, commands := standards, programs
	standards, programs = nil, map[string]program{}
	t.Cleanup(func() { standards, programs = previous, commands })
	var version string
	run := func(_ context.Context, build string) error { version = build; return nil }
	sample := NewStandardExtension("sample", "Run sample", nil, run, WithModule("optional"))
	if enabled, handoff := sample.Defaults(); enabled || !handoff {
		t.Fatal("new standard programs start disabled with official handoff available")
	}
	RegisterStandard(sample)
	RegisterStandard(NewStandardExtension("fixed", "", nil, run))
	off := moduleswitch.Off("optional")
	if got := StandardExtensions(off); len(got) != 1 || got[0].Subcommand() != "fixed" || ProgramOff(off, "fixed") {
		t.Fatalf("wrong active programs: %+v", got)
	}
	if len(StandardExtensions(moduleswitch.Set{})) != 2 || !ProgramOff(off, "sample") || !strings.Contains(ProgramUsage("personad"), "Run sample") {
		t.Fatal("registration did not follow the program switch or usage")
	}
	program, ok := LookupProgram("sample")
	if !ok || program(t.Context(), "1.2.3") != nil || version != "1.2.3" {
		t.Fatal("the registered subcommand did not run")
	}
	for _, invalid := range []StandardExtension{NewStandardExtension("", "", nil, run), NewStandardExtension("missing", "", nil, nil), sample} {
		func() {
			defer func() {
				if recover() == nil || len(StandardExtensions(moduleswitch.Set{})) != 2 {
					t.Errorf("accepted an invalid program: %+v", invalid)
				}
			}()
			RegisterStandard(invalid)
		}()
	}
}
