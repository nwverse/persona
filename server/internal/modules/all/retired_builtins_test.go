package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// TestRetiredBuiltinListIsWellFormed checks the composition-provided data
// list: every frozen manifest parses, names its own id, and declares the
// contribution the official successor must cover. The list is data; Core
// reads it without naming ids.
func TestRetiredBuiltinListIsWellFormed(t *testing.T) {
	ids := extension.RetiredBuiltinIDs()
	if len(ids) == 0 {
		t.Fatal("composition root registered no retired built-in manifests")
	}
	known := map[string]bool{}
	for _, id := range ids {
		if id == "" {
			t.Fatal("retired entry has an empty id")
		}
		if known[id] {
			t.Fatalf("duplicate retired id %q", id)
		}
		known[id] = true
		manifest, ok := extension.RetiredBuiltinManifest(id)
		if !ok || len(manifest) == 0 {
			t.Fatalf("%s: missing frozen manifest", id)
		}
		m, err := extension.Parse(manifest)
		if err != nil {
			t.Fatalf("%s: invalid frozen manifest: %v", id, err)
		}
		if m.ID != id {
			t.Fatalf("%s: manifest id %q differs", id, m.ID)
		}
		if len(m.Contributions()) == 0 {
			t.Fatalf("%s: frozen manifest declares no contribution the takeover can verify", id)
		}
	}
	// The first retirement wave is the default-on set that left the
	// default_on_builtin receipt in v0.26/v0.27.
	for _, id := range []string{"briefing", "second-opinion", "web-publishing", "knowledge-history"} {
		if !known[id] {
			t.Fatalf("retired list missing %s", id)
		}
	}
}
