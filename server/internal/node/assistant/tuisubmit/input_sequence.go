package tuisubmit

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

func (in tuiPendingInput) orderTime() time.Time {
	return cmp.Or(in.Order, in.Sent)
}

// Cache only the last ordering time. A collision or restart just requires
// reading the pending records again. Never use this hint for ownership.
var inputClocks [64]struct {
	sync.Mutex
	path   string
	launch string
	last   time.Time
}

func nextInputOrder(path, launch string, sent time.Time) time.Time {
	slot := &inputClocks[sha256.Sum256([]byte(path))[0]%64]
	slot.Lock()
	defer slot.Unlock()
	if slot.path != path || slot.launch != launch {
		slot.path, slot.launch, slot.last = path, launch, latestInputOrder(path)
	}
	if sent.After(slot.last) {
		slot.last = sent
		return time.Time{} // Sent already sorts correctly.
	}
	if next := slot.last.Add(time.Nanosecond); next.Year() <= 9999 {
		slot.last = next
	}
	return slot.last
}

// A best-effort seed must neither quarantine files outside the journal
// lock nor prevent accepting a tracked message when a read fails.
func latestInputOrder(path string) time.Time {
	var last time.Time
	consider := func(in tuiPendingInput) {
		if at := in.orderTime(); in.Status == "" && at.After(last) {
			last = at
		}
	}
	inputs, _ := readTUIInputs(path)
	for _, in := range inputs {
		consider(in)
	}
	dir := acceptedDir(path)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if f.Type().IsRegular() && strings.HasSuffix(f.Name(), ".json") {
			raw, err := os.ReadFile(filepath.Join(dir, f.Name()))
			var in tuiPendingInput
			if err == nil && json.Unmarshal(raw, &in) == nil {
				consider(in)
			}
		}
	}
	return last
}

// Start with acceptance order. Reorder only the slots with hub times so
// mixed receipts never require a pairwise choice between different clocks.
func orderInputs(inputs []tuiPendingInput) {
	slices.SortFunc(inputs, func(a, b tuiPendingInput) int {
		return cmp.Or(a.orderTime().Compare(b.orderTime()), cmp.Compare(a.ID, b.ID))
	})
	var known []tuiPendingInput
	for _, in := range inputs {
		if !in.HubAt.IsZero() {
			known = append(known, in)
		}
	}
	slices.SortStableFunc(known, func(a, b tuiPendingInput) int { return a.HubAt.Compare(b.HubAt) })
	for i := range inputs {
		if !inputs[i].HubAt.IsZero() {
			inputs[i], known = known[0], known[1:]
		}
	}
}
