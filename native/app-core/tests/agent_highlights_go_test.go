// go test -overlay supplies this reader to the existing ranking fixture package.
package agenthighlightsadapt_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agenthighlights/agenthighlightsadapt"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
)

func TestNativeHighlightsReference(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	b, err := os.ReadFile(filepath.Join(dir, "agent_highlights.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []json.RawMessage
	if err := json.Unmarshal(b, &inputs); err != nil {
		t.Fatal(err)
	}
	results := make([]any, len(inputs))
	for i, input := range inputs {
		var snapshot struct {
			Now     time.Time
			Records []fixtureRecord
		}
		if json.Unmarshal(input, &snapshot) != nil {
			continue
		}
		rows := make([]agenthighlightsadapt.Record, len(snapshot.Records))
		for j, row := range snapshot.Records {
			rows[j] = agenthighlightsadapt.Record(row)
		}
		results[i] = agenthighlightsadapt.Project(rows, clocktest.Fixed(snapshot.Now).Now())
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent_highlights.go.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
