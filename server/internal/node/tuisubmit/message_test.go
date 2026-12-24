package tuisubmit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTUIMessageText(t *testing.T) {
	dir := t.TempDir()
	text, err := MessageText([]map[string]any{
		{"type": "text", "text": "!rm -rf is not a command here"},
		{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "aGk="}},
	}, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "image-1-1.png")
	if text != " !rm -rf is not a command here\n\n[Image attached: "+path+"]" {
		t.Fatalf("text %q", text)
	}
	if b, _ := os.ReadFile(path); string(b) != "hi" {
		t.Fatalf("image %q", b)
	}
}
