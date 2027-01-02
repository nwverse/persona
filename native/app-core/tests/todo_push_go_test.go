// Read the actual decision builder before any transport-specific fitting.
package pushburst_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

func TestNativeDecisionReference(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	b, err := os.ReadFile(filepath.Join(dir, "todo_push.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []json.RawMessage
	if err := json.Unmarshal(b, &inputs); err != nil {
		t.Fatal(err)
	}
	results := make([]any, len(inputs))
	for i, input := range inputs {
		var c decidePushCase
		if json.Unmarshal(input, &c.Input) != nil {
			continue
		}
		p := pushburst.DecidePayloadIn(c.Input.Owner, "", "", "", "", "", c.Input.Todo)
		aps := p["aps"].(map[string]any)
		wire, err := json.Marshal(map[string]any{"category": aps["category"], "mutable_content": aps["mutable-content"] == 1, "todo": p["todo"]})
		if err != nil {
			t.Fatal(err)
		}
		// Compare the whole wire string, including legacy HTML escapes and key order.
		results[i] = string(wire)
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "todo_push.go.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
