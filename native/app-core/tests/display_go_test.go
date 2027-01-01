// Loaded by display_differential.mjs using go test -overlay. Invoke the real reader,
// without exposing either the fixture expectations or the Rust answers.
package modelname_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/modelname"
)

func TestNativeModelNames(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("PERSONA_MODEL_REQUESTS"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []struct {
		Operation string `json:"operation"`
		ID        string `json:"id"`
		Picked    string `json:"picked"`
		Answered  string `json:"answered"`
		Input     string `json:"input"`
	}
	if err := json.Unmarshal(raw, &inputs); err != nil {
		t.Fatal(err)
	}
	results := make([]any, len(inputs))
	for i, r := range inputs {
		switch r.Operation {
		case "display":
			results[i] = map[string]string{"name": modelname.Display(r.ID), "context": modelname.ContextSize(r.ID)}
		case "same":
			results[i] = modelname.Same(r.Picked, r.Answered)
		case "compact":
			results[i] = modelname.CompactDisplay(r.Input)
		default:
			t.Fatalf("unknown operation at %d", i)
		}
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PERSONA_MODEL_RESULTS"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
}
