package agy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestCatalogCopiesEfforts ensures every catalog hit returns an independent
// copy of the effort list: mutating a returned entry must not pollute the
// process-scope cache or a later lookup.
func TestCatalogCopiesEfforts(t *testing.T) {
	modelCatalog.mu.Lock()
	old := modelCatalog.byID
	modelCatalog.byID = map[string]catalogEntry{}
	modelCatalog.mu.Unlock()
	t.Cleanup(func() {
		modelCatalog.mu.Lock()
		modelCatalog.byID = old
		modelCatalog.mu.Unlock()
	})

	const id = "copy-isolation-model"
	if !RecordCatalog([]proto.AgentModel{{ID: id, Efforts: []string{"low", "high"}, DefaultEffort: "low"}}) {
		t.Fatal("RecordCatalog reported no change")
	}
	first, ok := CatalogFor(CatalogRows{}, id)
	if !ok || len(first.Efforts) != 2 || first.DefaultEffort != "low" {
		t.Fatalf("first lookup = %+v ok=%v", first, ok)
	}
	first.Efforts[0] = "mutated-by-caller"

	second, ok := CatalogFor(CatalogRows{}, id)
	if !ok {
		t.Fatal("second lookup missed the cached entry")
	}
	if second.Efforts[0] != "low" {
		t.Fatalf("caller mutation polluted catalog: %v", second.Efforts)
	}
}
