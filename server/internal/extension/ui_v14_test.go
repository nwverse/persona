package extension

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestUIVersion14FitAndDowngrade(t *testing.T) {
	if UIVersion != 14 {
		t.Fatalf("UIVersion = %d, want 14", UIVersion)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "extension", "examples", "View.v14-matrix-grid.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v14 View
	if err := json.Unmarshal(raw, &v14); err != nil {
		t.Fatal(err)
	}
	slot, _ := Slot("nav_page")
	if _, err := Fit(&v14, slot, 14); err != nil {
		t.Fatalf("Fit at v14 failed: %v", err)
	}
	if v14.Model == nil || v14.DisplayMode != "side_panel" {
		t.Fatalf("Fit at v14 stripped v14 view fields: model=%v display_mode=%q", v14.Model, v14.DisplayMode)
	}
	if len(v14.Sections) != 2 || v14.Sections[1].Items[0].Type != wire.ComponentMatrixGrid {
		t.Fatalf("Fit at v14 altered matrix_grid: %+v", v14.Sections)
	}

	// Downgrade to ui_version 13 must strip Model, DisplayMode, Action.Set, and v14 components cleanly.
	var v13 View
	if err := json.Unmarshal(raw, &v13); err != nil {
		t.Fatal(err)
	}
	if _, err := Fit(&v13, slot, 13); err != nil {
		t.Fatalf("Fit at v13 failed: %v", err)
	}
	if v13.Model != nil || v13.DisplayMode != "" {
		t.Fatalf("Fit at v13 leaked v14 view fields: model=%v display_mode=%q", v13.Model, v13.DisplayMode)
	}
	for _, s := range v13.Sections {
		for _, item := range s.Items {
			if wire.ComponentSince[item.Type] >= 14 {
				t.Fatalf("Fit at v13 leaked v14 component %q", item.Type)
			}
			if item.Action != nil && item.Action.Set != nil {
				t.Fatalf("Fit at v13 leaked Action.Set on %q", item.Type)
			}
		}
	}
}
