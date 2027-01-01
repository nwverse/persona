package moduleslot

import (
	"encoding/json"
	"testing"
)

func TestOnlyItemAdmitsExactlyTheApprovedItem(t *testing.T) {
	type item struct {
		ID    string   `json:"id"`
		Hosts []string `json:"hosts,omitempty"`
	}
	approved := item{ID: "a", Hosts: []string{"a.example"}}
	for raw, want := range map[string]bool{
		`[{"id":"a","hosts":["a.example"]}]`:            true,
		`[{"id":"a","hosts":["b.example"]}]`:            false,
		`[{"id":"a","hosts":["a.example"],"extra":1}]`:  false,
		`[{"id":"a","hosts":["a.example"]},{"id":"b"}]`: false,
		`[{"id":"a","hosts":["a.example"]}] []`:         false,
		`[]`:                                            false,
		``:                                              false,
	} {
		if got := OnlyItem(json.RawMessage(raw), approved); got != want {
			t.Errorf("OnlyItem(%s) = %v", raw, got)
		}
	}
}
