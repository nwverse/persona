// Go test overlay for the optional batch. No server source or shared fixtures are written.
package prompts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeInjectedBatch(t *testing.T) {
	dir := os.Getenv("PERSONA_INJECTED_TEST_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("expected an absolute batch directory")
	}
	data, err := os.ReadFile(filepath.Join(dir, "texts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	if err := json.Unmarshal(data, &texts); err != nil {
		t.Fatal(err)
	}
	results := make([]*proto.Injected, len(texts))
	for i, text := range texts {
		results[i] = ParseInjected(text)
	}
	data, err = json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
