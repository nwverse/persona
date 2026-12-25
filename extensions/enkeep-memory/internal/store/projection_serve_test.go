package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestServeProjectionDropsHeavyLedgers covers the published serving
// projection never pins the full graph, items table, or proposals even when
// their leases are still held; the resident hot graph index is preserved.
func TestServeProjectionDropsHeavyLedgers(t *testing.T) {
	st, err := OpenWithOptions(t.TempDir(), OpenOptions{
		LazyEvidence: true, LazyLedgers: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()

	st.S.Graph = &Graph{
		Nodes:      map[string]*Node{"n-1": {ID: "n-1", Type: entry.ScopeProject, Name: "Synthetic"}},
		Assertions: map[string]*Assertion{},
	}
	st.S.Items = map[string]*Item{"it-1": {ID: "it-1"}}
	st.S.Proposals = []*Proposal{{
		ID: "p-1", Kind: "person_card", Status: "blocked", Title: "Synthetic",
		Change: json.RawMessage(`{"facts":["heavy payload"]}`),
	}}
	st.S.graphHot = &GraphHotIndex{}

	// Generic CoW projection still shares the heavy objects (existing contract).
	generic := st.ReadProjection(time.Now())
	if generic.Graph == nil || generic.Items == nil || len(generic.Proposals) == 0 {
		t.Fatal("generic ReadProjection must preserve CoW-sharing semantics")
	}

	serve := st.ReadServeProjection(time.Now())
	if serve.Graph != nil {
		t.Fatal("serve projection carried the full Graph")
	}
	if serve.Items != nil {
		t.Fatal("serve projection carried Items")
	}
	if len(serve.Proposals) != 1 || serve.Proposals[0].ID != "p-1" || serve.Proposals[0].Status != "blocked" {
		t.Fatalf("serve projection must keep a lightweight proposal summary, got %+v", serve.Proposals)
	}
	if len(serve.Proposals[0].Change) != 0 {
		t.Fatal("proposal summary must not carry the heavy change payload")
	}
	if serve.graphHot == nil {
		t.Fatal("resident graphHot index must be retained")
	}
	if serve.readCache == nil {
		t.Fatal("shared read cache must be carried into the projection")
	}
}
