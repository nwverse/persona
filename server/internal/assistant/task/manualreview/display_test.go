package manualreview

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/directionid"
)

// A stored fixed-key document is shown under the current leads and saved back without moving either row to another
// direction: x was handed to y, while x now leads its own new direction dir_new.
func TestDisplayAndSaveRoundTripKeepsDirections(t *testing.T) {
	ctx := context.Background()
	const stored = `{"mode":"off","directions":{"x":"enforce","dir_new":"off"}}`

	fixedOf := map[string]string{"y": "x", "x": "dir_new"}
	resolve := func(_ context.Context, id string) (directionid.ID, error) {
		return directionid.ParseID(fixedOf[id]), nil
	}
	leadOf := func(_ context.Context, key string) (string, bool) {
		switch key {
		case "x":
			return "y", true
		case "dir_new":
			return "x", true
		}
		return key, false
	}

	shown, err := DisplayDocument(ctx, json.RawMessage(stored), leadOf)
	if err != nil {
		t.Fatal(err)
	}
	var displayed struct {
		Directions map[string]string `json:"directions"`
	}
	if err := json.Unmarshal(shown, &displayed); err != nil {
		t.Fatal(err)
	}
	if displayed.Directions["y"] != "enforce" || displayed.Directions["x"] != "off" {
		t.Fatalf("display keys = %v, want y=enforce x=off", displayed.Directions)
	}

	saved, err := RewriteKeys(ctx, shown, resolve)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(saved)
	if err != nil {
		t.Fatal(err)
	}
	if c.Directions["x"] != "enforce" || c.Directions["dir_new"] != "off" {
		t.Fatalf("saved keys = %v, want x=enforce dir_new=off", c.Directions)
	}

	// The effective policy follows the fixed directions for both leads.
	if c.For(directionid.ParseID("x")) != Enforce {
		t.Fatal("y's direction must stay enforce after the round trip")
	}
	if c.For(directionid.ParseID("dir_new")) != Off {
		t.Fatal("x's new direction must stay off after the round trip")
	}
}

// An unresolved stored row is shown as-is and preserved on save instead of being dropped.
func TestDisplayKeepsUnresolvedRow(t *testing.T) {
	ctx := context.Background()
	const stored = `{"mode":"off","directions":{"gone":"enforce"}}`
	lead := func(_ context.Context, key string) (string, bool) { return "", false }
	shown, err := DisplayDocument(ctx, json.RawMessage(stored), lead)
	if err != nil {
		t.Fatal(err)
	}
	if string(shown) != stored {
		t.Fatalf("unresolved row changed display: %s", shown)
	}
	resolve := func(_ context.Context, id string) (directionid.ID, error) {
		return directionid.ParseID(""), nil // not a direction
	}
	saved, err := RewriteKeys(ctx, shown, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if string(saved) != stored {
		t.Fatalf("unresolved row was not preserved: %s", saved)
	}
}
