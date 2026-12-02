package qrtext

import (
	"strings"
	"testing"
)

func TestRows(t *testing.T) {
	rows, size, err := Rows("https://example.com/pair")
	if err != nil {
		t.Fatal(err)
	}
	if size <= 0 || len(rows) != size {
		t.Fatalf("len(rows)=%d size=%d", len(rows), size)
	}
	for i, r := range rows {
		if len(r) != size || strings.Trim(r, "01") != "" {
			t.Fatalf("row %d invalid: %q", i, r)
		}
	}
}

func TestRowsRejectsOversizedInput(t *testing.T) {
	if _, _, err := Rows(strings.Repeat("a", 5000)); err == nil {
		t.Fatal("expected error for oversized QR payload")
	}
}
