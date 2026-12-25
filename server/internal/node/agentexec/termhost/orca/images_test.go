package orca

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A waiting message's pictures come back from their files as they are; what is gone, no picture, no file or too large is
// left out.
func TestPicturesReadsBackWhatIsThere(t *testing.T) {
	const png, heic = "\x89PNG\r\n\x1a\n.....", "ftypheic"
	dir := t.TempDir()
	for name, content := range map[string]string{"shot.png": png, "no-ending": png, "photo.HEIC": heic, "notes.png": "words", "large.png": png} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(dir, "large.png"), pictureMax+1); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, name := range []string{"shot.png", "gone.png", "notes.png", ".", "large.png", "no-ending", "photo.HEIC"} {
		paths = append(paths, filepath.Join(dir, name))
	}
	got := Pictures(paths)
	want := []proto.Image{{Mime: "image/png", Data: png}, {Mime: "image/png", Data: png}, {Mime: "image/heic", Data: heic}}
	if len(got) != len(want) {
		t.Fatalf("read back %d pictures, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Mime != w.Mime || got[i].Data != base64.StdEncoding.EncodeToString([]byte(w.Data)) {
			t.Errorf("picture %d is %s, %d characters", i, got[i].Mime, len(got[i].Data))
		}
	}
}
