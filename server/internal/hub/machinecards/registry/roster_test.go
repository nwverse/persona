package registry

import (
	"sync"
	"testing"
)

func TestMachineRosterSnapshotIsolationAndRace(t *testing.T) {
	s := &Service[string, *busConnStub]{}
	a, b := "a", "b"
	s.fleet.machines = []string{a, b}
	s.fleet.byID = map[string]string{"a": a, "b": b}
	sn := s.SnapshotRoster()
	if sn.Order[0] != a || sn.Index["b"] != b {
		t.Fatal("snapshot must copy the current order and index")
	}
	sn.Order[0], sn.Index["a"] = "", ""
	if got := s.MachinesNow(); got[0] != a {
		t.Fatal("returned order mutation polluted the live fleet")
	}
	if s.MachineByID("a") != a {
		t.Fatal("snapshot index mutation polluted the live byID map")
	}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if w == 0 {
					order := []string{a, b}
					if i&1 == 1 {
						order[0], order[1] = b, a
					}
					s.ReplaceRoster(order, map[string]string{"a": a, "b": b})
					order[0] = ""
					continue
				}
				r := s.SnapshotRoster()
				for _, id := range r.Order {
					if r.Index[id] != id {
						t.Error("snapshot index and order are not one generation")
					}
				}
				r.Order[0], r.Index["a"] = "", ""
				if s.MachineByID("b") != b {
					t.Error("concurrent snapshot reads lost the live id index")
				}
			}
		}(w)
	}
	wg.Wait()
}

type busConnStub struct{}

func TestRosterReplacementsCopyInputs(t *testing.T) {
	var s Service[string, *busConnStub]
	for _, replace := range []func([]string, map[string]string){
		s.ReplaceRoster,
		func(order []string, index map[string]string) {
			s.ReplaceRosterOrder(order)
			s.ReplaceRosterIndex(index)
		},
	} {
		order, index := []string{"a"}, map[string]string{"a": "a"}
		replace(order, index)
		order[0] = "b"
		delete(index, "a")
		if got := s.MachinesNow(); len(got) != 1 || got[0] != "a" || s.MachineByID("a") != "a" {
			t.Fatalf("caller mutated the published roster: %+v", s.SnapshotRoster())
		}
	}
}
