// Loaded only by message_differential.mjs through go test -overlay.
package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeMessageClipping(t *testing.T) {
	dir := os.Getenv("PERSONA_CLIP_TEST_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []string
	if err := json.Unmarshal(raw, &inputs); err != nil {
		t.Fatal(err)
	}
	for i, input := range inputs {
		inputs[i] = string(clipJSON(json.RawMessage(input)))
	}
	out, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
