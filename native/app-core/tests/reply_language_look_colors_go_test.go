// Loaded with go test -overlay for the optional cross-reader batch. The package
// under test and the hub's straight-RGBA reader receive only the original inputs.
package textlang_test

import (
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/lookmedia"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textlang"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestNativeReplyLanguageLookColors(t *testing.T) {
	dir := os.Getenv("PERSONA_REPLY_COLOR_TEST_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("expected a temporary directory for the batch")
	}
	data, err := os.ReadFile(filepath.Join(dir, "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs struct {
		Replies []proto.Item `json:"replies"`
		Colors  [][]byte     `json:"colors"`
	}
	if err := json.Unmarshal(data, &inputs); err != nil {
		t.Fatal(err)
	}
	languages := make([]string, len(inputs.Replies))
	for i, reply := range inputs.Replies {
		languages[i] = textlang.Of(transcript.Unclipped(reply))
	}
	seeds := make([]string, len(inputs.Colors))
	for i, pixels := range inputs.Colors {
		if len(pixels) == 0 || len(pixels)%4 != 0 {
			t.Fatalf("invalid test pixels at row %d", i)
		}
		img := &image.NRGBA{Pix: pixels, Stride: len(pixels), Rect: image.Rect(0, 0, len(pixels)/4, 1)}
		primary, _ := lookmedia.ExtractAutoSeed(img)
		seeds[i] = lookmedia.FormatHexColor(primary)
	}
	out, err := json.Marshal(map[string][]string{"languages": languages, "seeds": seeds})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
