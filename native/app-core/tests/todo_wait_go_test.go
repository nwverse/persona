// A Go test overlay on the existing projection package. Reuse its exact JSON-to-Facts
// adapter, including the separate session list and the manager's step relationship pass.
package projection

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNativeWaitReplay(t *testing.T) {
	dir := os.Getenv("PERSONA_PROJECTION_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "waits.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []viewInput
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	results := make([]*assistantwire.TodoWait, len(rows))
	for i, row := range rows {
		views, waits := ViewsAndWaits(viewList(t, row), row.Now)
		if (views[0].Phase == assistantwire.TodoPhaseWaiting) != (waits[0] != nil) {
			t.Fatalf("row %d: inconsistent phase and wait", i)
		}
		if w := waits[0]; w != nil {
			out, err := json.Marshal(w)
			if err != nil {
				t.Fatal(err)
			}
			if problem := holdsToWait(t, out); problem != "" {
				t.Fatalf("row %d: %s", i, problem)
			}
		}
		results[i] = waits[0]
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wait-results.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
