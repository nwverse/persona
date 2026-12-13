package exttools

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCatalogDigest(t *testing.T) {
	tools := []proto.Tool{{Name: "direct"}, {Name: "folded", DeferLoading: true}}
	digest := func() string {
		t.Helper()
		d, err := CatalogDigest(tools)
		if err != nil || d == "" {
			t.Fatalf("digest %q: %v", d, err)
		}
		return d
	}
	for i := range tools {
		tools[i].InputSchema = json.RawMessage(`{"type":"integer","minimum":9007199254740992}`)
		before := digest()
		tools[i].InputSchema = json.RawMessage(`{ "minimum":9007199254740992, "type":"integer" }`)
		slices.Reverse(tools)
		if digest() != before {
			t.Fatal("ordering changed the digest")
		}
		slices.Reverse(tools)
		tools[i].InputSchema = json.RawMessage(`{"minimum":9007199254740993,"type":"integer"}`)
		if digest() == before {
			t.Fatalf("schema change missed for %s", tools[i].Name)
		}
	}
}
