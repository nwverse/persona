//go:build !darwin

package doctor

import (
	"slices"
	"testing"
)

func TestParseOwnerProcessPS(t *testing.T) {
	got, err := parseOwnerProcessPS([]byte("  101 /usr/bin/codex resume\n202 /usr/local/bin/claude --print\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.Equal(got[101], []string{"/usr/bin/codex", "resume"}) || !slices.Equal(got[202], []string{"/usr/local/bin/claude", "--print"}) {
		t.Fatalf("unexpected parsed table: %+v", got)
	}
	for _, bad := range []string{"101\n", "0 /bin/sh\n", "abc /bin/sh\n"} {
		if _, err := parseOwnerProcessPS([]byte(bad)); err == nil {
			t.Fatalf("malformed ps row %q accepted", bad)
		}
	}
}
