package toolriskadapt

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// The ratchet: every built-in MCP tool (the prompts registry) has a class in builtinTools, and every name there is a
// built-in tool. A new tool fails here until its class is written down.
func TestEveryBuiltinToolHasAClass(t *testing.T) {
	names := prompts.ToolNames()
	if len(names) < 100 {
		t.Fatalf("only %d built-in MCP tools: the registry did not load", len(names))
	}
	for _, n := range names {
		if _, ok := builtinTools[n]; !ok {
			t.Errorf("the built-in MCP tool %s has no risk class: add it to builtinTools (builtin.go)", n)
		}
	}
	for n := range builtinTools {
		if !slices.Contains(names, n) {
			t.Errorf("builtinTools names %s, which is no built-in MCP tool (server/internal/prompts/mcp): remove it", n)
		}
	}
}

// phoneToolDeclarations are where the apps declare their phone tools' names, under the repository's root, and how a
// declaration reads in each. Every file that declares one is named whole, so check-fast runs this test when one
// changes; CI's server lane watches both directories (scripts/ci/paths.py SERVER_CLIENT_INPUTS).
var phoneToolDeclarations = []struct {
	decl  *regexp.Regexp
	files []string // all in one directory, which the test reads whole
}{
	{regexp.MustCompile(`name: "(phone_[a-z_]+)"`), []string{
		"apple/Persona/PhoneTools/AlarmsTool.swift",
		"apple/Persona/PhoneTools/CalendarTool.swift",
		"apple/Persona/PhoneTools/CallTool.swift",
		"apple/Persona/PhoneTools/ClipboardTool.swift",
		"apple/Persona/PhoneTools/ContactsTool.swift",
		"apple/Persona/PhoneTools/DeviceTool.swift",
		"apple/Persona/PhoneTools/HealthRecords.swift",
		"apple/Persona/PhoneTools/HealthTool.swift",
		"apple/Persona/PhoneTools/HomeTool.swift",
		"apple/Persona/PhoneTools/LocationTool.swift",
		"apple/Persona/PhoneTools/MapsTool.swift",
		"apple/Persona/PhoneTools/MediaTool.swift",
		"apple/Persona/PhoneTools/MessagesTool.swift",
		"apple/Persona/PhoneTools/NotificationsTool.swift",
		"apple/Persona/PhoneTools/PhotosTool.swift",
		"apple/Persona/PhoneTools/RemindersTool.swift",
		"apple/Persona/PhoneTools/ShortcutsTool.swift",
		"apple/Persona/PhoneTools/WorkoutTool.swift",
	}},
	{regexp.MustCompile(`tool\("(phone_[a-z_]+)"`), []string{
		"android/platform/phonetools/src/main/kotlin/persona/platform/phonetools/PhoneToolCatalog.kt",
	}},
}

// Every phone tool the apps declare has a class in phoneTools, and every name there is one an app declares. Every
// file of the two directories that declares a phone tool is listed in phoneToolDeclarations.
func TestEveryPhoneToolHasAClass(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	declared := map[string]bool{}
	for _, d := range phoneToolDeclarations {
		// The directory is derived, never written whole: check-fast and its drift check read a quoted client path as
		// the files this test reads, and the test reads only the named files' declarations.
		dir := path.Dir(d.files[0])
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no files (%v)", dir, err)
		}
		found := 0
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				continue // a directory
			}
			ms := d.decl.FindAllStringSubmatch(string(raw), -1)
			rel := dir + "/" + filepath.Base(f)
			if len(ms) > 0 && !slices.Contains(d.files, rel) {
				t.Errorf("%s declares phone tools: add %q to phoneToolDeclarations (tables_test.go)", rel, rel)
			}
			if len(ms) == 0 && slices.Contains(d.files, rel) {
				t.Errorf("%s declares no phone tool: remove it from phoneToolDeclarations (tables_test.go)", rel)
			}
			for _, m := range ms {
				declared[m[1]] = true
				found++
			}
		}
		for _, rel := range d.files {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Errorf("%s is gone: remove it from phoneToolDeclarations (tables_test.go)", rel)
			}
		}
		if found == 0 {
			t.Fatalf("%s declares no phone tool: has the declaration's shape changed?", dir)
		}
	}
	for n := range declared {
		if _, ok := phoneTools[n]; !ok {
			t.Errorf("the phone tool %s has no risk class: add it to phoneTools (phone.go)", n)
		}
	}
	for n := range phoneTools {
		if !declared[n] {
			t.Errorf("phoneTools names %s, which no app declares: remove it", n)
		}
	}
}
