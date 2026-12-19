package filehash

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestSHA256AndSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.bin")
	data := []byte("persona-filehash-sample")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	raw := sha256.Sum256(data)
	want := hex.EncodeToString(raw[:])

	gotSum, gotSize, err := SHA256Size(path)
	if err != nil {
		t.Fatal(err)
	}
	if gotSum != want || gotSize != int64(len(data)) {
		t.Fatalf("SHA256Size = (%q, %d), want (%q, %d)", gotSum, gotSize, want, len(data))
	}
	gotOnly, err := SHA256(path)
	if err != nil || gotOnly != want {
		t.Fatalf("SHA256 = (%q, %v), want (%q, nil)", gotOnly, err, want)
	}
}

func TestSHA256MissingFile(t *testing.T) {
	if _, err := SHA256(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("expected error for missing file")
	}
}
