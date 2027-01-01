// Compiled only via go test -overlay by fold_summary_oracles.mjs.
package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeFoldSummary(t *testing.T) {
	dir := os.Getenv("PERSONA_FOLD_TEST_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	var runs []struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(data, &runs); err != nil {
		t.Fatal(err)
	}
	type summary struct {
		Changes []proto.FoldChange `json:"changes"`
		Sources []proto.FoldSource `json:"sources"`
	}
	out := make([]summary, len(runs))
	for i, run := range runs {
		out[i] = summary{foldChanges(run.Items), foldSources(run.Items)}
		if out[i].Sources == nil { // The fixture represents an omitted fold.sources as [].
			out[i].Sources = []proto.FoldSource{}
		}
	}
	data, err = json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "output.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
