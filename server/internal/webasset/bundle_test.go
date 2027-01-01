package webasset

import (
	"io"
	"testing"
	"testing/fstest"
)

func TestBundleFiles(t *testing.T) {
	files := BundleFiles{"index.html": []byte("hello"), "looks/a.png": {1, 2}, "looks/pet/b.png": {3}}
	if err := fstest.TestFS(files, "index.html", "looks/a.png", "looks/pet/b.png"); err != nil {
		t.Fatal(err)
	}
	f, err := files.Open("index.html")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.(io.Seeker).Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	other, err := files.Open("index.html")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if b, err := io.ReadAll(other); err != nil || string(b) != "hello" {
		t.Fatalf("shared cursor: %q, %v", b, err)
	}
	if b, err := io.ReadAll(f); err != nil || string(b) != "llo" {
		t.Fatalf("unexpected range: %q, %v", b, err)
	}
}
