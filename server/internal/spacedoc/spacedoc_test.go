package spacedoc_test

import (
	"github.com/nwverse/persona/server/internal/spacedoc"
	a "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
	"strings"
	"testing"
)

func TestSpaceDocument(t *testing.T) {
	b, e := spacedoc.Begin, spacedoc.End
	old := "notes" + b + "\nold\n" + e + "after"
	if got, why := a.MergeHumanAndState(old, b+"\nnew\n"+e); why != "" || got != "notes"+b+"\nnew\n"+e+"after" {
		t.Fatal(got, why)
	}
	if a.SameManaged(old, b+"old"+e) || !a.SameManaged(old, "more"+old) {
		t.Fatal("raw bytes")
	}
	x := strings.ReplaceAll(old, ":state:", ":other:")
	if a.SameManaged(old+x, x+old) || a.SameManaged(old, old+b) {
		t.Fatal("block order")
	}
	for _, s := range []string{"", old + old, e + b} {
		if _, why := a.ApplyStateUpdate(s, "x"); why != "no_state_block" {
			t.Fatal(why)
		}
	}
	if _, why := a.ApplyStateUpdate(old, strings.Repeat("x", 2049)); why != "too_large" {
		t.Fatal(why)
	}
	if !a.Valid(strings.Repeat("x", 65536)) || a.Valid(strings.Repeat("x", 65537)) || a.Valid("\xff") {
		t.Fatal("invalid length or encoding")
	}
}
