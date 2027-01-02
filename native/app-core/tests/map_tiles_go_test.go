// Loaded into the manager's package by the local go test overlay only.
package extmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNativeTileReader(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	data, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows struct {
		Descriptor []struct {
			Config mapTilesConfig
			Lang   i18n.Lang
		}
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	type projected struct {
		Source  string           `json:"source,omitempty"`
		Answer  extwire.MapTiles `json:"map_tiles"`
		Refused bool             `json:"refused,omitempty"`
	}
	results := make([]projected, len(rows.Descriptor))
	for i, r := range rows.Descriptor {
		source, why := mapTileSourceOf(r.Config)
		results[i] = projected{Source: source.template, Answer: source.wire(r.Lang), Refused: why != ""}
	}
	raw, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "descriptor.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
