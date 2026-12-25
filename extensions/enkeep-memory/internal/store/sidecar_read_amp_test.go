package store

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// buildEvidenceHeavySplitStore creates many entries whose evidence rows exceed
// one sparse block so point lookups cross multiple blocks.
func buildEvidenceHeavySplitStore(t *testing.T, n int) (string, []*entry.Entry) {
	t.Helper()
	ents := make([]*entry.Entry, 0, n)
	for i := 0; i < n; i++ {
		id := "synth-ev-" + itoa(i)
		ev := make([]entry.Evidence, 0, 3)
		for j := 0; j < 3; j++ {
			ev = append(ev, entry.Evidence{
				Source:    entry.SrcChat,
				Ref:       "chats/synth-" + itoa(i) + "-" + itoa(j),
				Day:       "2026-12-20",
				N:         j + 1,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Synthetic evidence row " + itoa(i) + "/" + itoa(j),
			})
		}
		ents = append(ents, &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic entry " + itoa(i), First: "2026-12-01", Last: "2026-12-20",
			Count: 3, Evidence: ev,
		})
	}
	return buildLazyTestSplitStore(t, ents), ents
}

func openLazyServe(t *testing.T, dir string) *Store {
	t.Helper()
	st, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestEvidenceLookupWindowStaysWithinOneBlock verifies the read window
// is bounded by the sparse block span and results equal a full-file reference.
func TestEvidenceLookupWindowStaysWithinOneBlock(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 90)
	st := openLazyServe(t, dir)
	es := st.S.evSidecar
	if es == nil {
		t.Fatal("evidence sidecar missing")
	}
	if err := es.ensureLazy(); err != nil {
		t.Fatalf("ensureLazy: %v", err)
	}
	if len(es.sparse) < 2 {
		t.Fatalf("want multiple sparse blocks, got %d", len(es.sparse))
	}
	es.ioMu.RLock()
	maxWindow := int64(0)
	for i, ref := range es.sparse {
		end := es.sortedBytes
		if i+1 < len(es.sparse) {
			end = es.sparse[i+1].Off
		}
		if w := end - ref.Off; w > maxWindow {
			maxWindow = w
		}
	}
	gen := es.gen
	es.ioMu.RUnlock()
	if maxWindow <= 0 {
		t.Fatal("no block window computed")
	}

	// Reference: full sequential load of the generation.
	ref := map[string][]entry.Evidence{}
	if _, err := loadEvidenceSidecar(dir, gen, -1, func(id string, ev []entry.Evidence) {
		ref[id] = ev
	}); err != nil {
		t.Fatalf("reference load: %v", err)
	}

	for _, e := range ents {
		got, ok, err := es.lookup(e.ID)
		if err != nil || !ok {
			t.Fatalf("lookup %s ok=%v err=%v", e.ID, ok, err)
		}
		want := ref[e.ID]
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("lookup %s mismatch vs full scan (got %d rows, want %d)", e.ID, len(got), len(want))
		}
		if w := es.lastWindowBytes.Load(); w > maxWindow {
			t.Fatalf("read window %d exceeds block window %d for %s", w, maxWindow, e.ID)
		}
	}
	// Missing id in the sorted region must also stay within a block.
	if _, ok, err := es.lookup("synth-ev-zz-missing"); err != nil || ok {
		t.Fatalf("missing id ok=%v err=%v", ok, err)
	}
	if w := es.lastWindowBytes.Load(); w > maxWindow {
		t.Fatalf("missing-id window %d exceeds block %d", w, maxWindow)
	}
}

// TestReadThroughCacheSingleReadPerID verifies repeated page builds
// resolve each lazy id from the unified cache after the first sidecar read.
func TestReadThroughCacheSingleReadPerID(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 40)
	st := openLazyServe(t, dir)
	state := st.S

	first := make([][]entry.Evidence, len(ents))
	for i, e := range ents {
		first[i] = state.EntryEvidence(state.Entries[e.ID])
		if len(first[i]) == 0 {
			t.Fatalf("evidence missing for %s", e.ID)
		}
	}
	readsAfterFirst := st.S.evSidecar.ReadCount()
	if readsAfterFirst == 0 {
		t.Fatal("expected sidecar reads on first pass")
	}

	for i, e := range ents {
		got := state.EntryEvidence(state.Entries[e.ID])
		if !reflect.DeepEqual(got, first[i]) {
			t.Fatalf("cached evidence mismatch for %s", e.ID)
		}
	}
	if readsAfterSecond := st.S.evSidecar.ReadCount(); readsAfterSecond != readsAfterFirst {
		t.Fatalf("second pass added %d sidecar reads (total %d -> %d)",
			readsAfterSecond-readsAfterFirst, readsAfterFirst, readsAfterSecond)
	}
	stats := state.ServeReadCacheStats()
	if stats.Bytes <= 0 || stats.Bytes > ServeReadCacheMaxBytes {
		t.Fatalf("cache bytes out of range: %+v", stats)
	}
}

// TestAcquireServeTransientNeverStreamsWholeFiles verifies taking the
// lease and reading entries must not trigger streamAll on the sidecars.
func TestAcquireServeTransientNeverStreamsWholeFiles(t *testing.T) {
	dir, _ := buildEvidenceHeavySplitStore(t, 10)
	st := openLazyServe(t, dir)
	release := st.S.AcquireServeTransient()
	defer release()

	for _, id := range []string{"synth-ev-0", "synth-ev-1", "synth-ev-2"} {
		e := st.S.Entries[id]
		_ = st.S.EntryEvidence(e)
	}
	if got := st.S.hotSidecar.streamAllCalls.Load(); got != 0 {
		t.Fatalf("hot streamAll calls = %d, want 0", got)
	}
	if got := st.S.msSidecar.streamAllCalls.Load(); got != 0 {
		t.Fatalf("member-summary streamAll calls = %d, want 0", got)
	}
	release()
}

// TestEvidencePersistentFDAndIncrementalTail verifies point lookups
// reuse one reader fd, and an appended tail record is picked up incrementally
// without reopening the fd or dropping sparse state.
func TestEvidencePersistentFDAndIncrementalTail(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 10)
	st := openLazyServe(t, dir)
	es := st.S.evSidecar
	if _, _, err := es.lookup(ents[0].ID); err != nil {
		t.Fatal(err)
	}
	opens := es.OpenCount()
	if opens != 1 {
		t.Fatalf("initial opens = %d, want 1", opens)
	}
	if es.dataFile == nil {
		t.Fatal("persistent reader fd missing")
	}

	// Append a new committed record, mimicking the writer path.
	newID := "synth-ev-tail-new"
	rec := evidenceRecord{ID: newID, Ev: []entry.Evidence{{
		Source: entry.SrcChat, Ref: "chats/tail-new", Day: "2026-12-25", N: 1,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "tail quote",
	}}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	path := evidenceGenPath(dir, es.gen)
	es.ioMu.Lock()
	wf, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	if _, err := wf.Write(line); err != nil {
		_ = wf.Close()
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	if err := wf.Sync(); err != nil {
		_ = wf.Close()
		es.ioMu.Unlock()
		t.Fatal(err)
	}
	_ = wf.Close()
	es.size += int64(len(line))
	es.records++
	es.ioMu.Unlock()

	got, ok, err := es.lookup(newID)
	if err != nil || !ok || len(got) != 1 {
		t.Fatalf("incremental tail lookup ok=%v len=%d err=%v", ok, len(got), err)
	}
	if es.OpenCount() != opens {
		t.Fatalf("reopened fd after append: opens %d -> %d", opens, es.OpenCount())
	}
	if es.dataFile == nil {
		t.Fatal("reader fd dropped after incremental scan")
	}
}

// TestEntrySidecarsKeepFDAndBlocksAcrossTailDirty verifies the same incremental
// reset contract for hot-entry and member-summary sidecars.
func TestEntrySidecarsKeepFDAndBlocksAcrossTailDirty(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 10)
	st := openLazyServe(t, dir)

	hs := st.S.hotSidecar
	if _, _, err := hs.lookup(ents[0].ID); err != nil {
		t.Fatalf("hot lookup: %v", err)
	}
	if hs.dataFile == nil || len(hs.blocks) == 0 {
		t.Fatal("hot reader fd or blocks missing")
	}
	hotFD := hs.dataFile
	hotOpens := hs.OpenCount()
	hs.markTailDirtyLocked()
	if hs.dataFile != hotFD || hs.OpenCount() != hotOpens {
		t.Fatal("hot sidecar reopened or replaced fd on tail dirty")
	}

	ms := st.S.msSidecar
	if ms == nil {
		t.Fatal("member-summary sidecar missing")
	}
	if _, _, err := ms.lookup("synth-ms-missing"); err != nil {
		t.Fatalf("ms lookup: %v", err)
	}
	if ms.dataFile == nil {
		t.Fatal("ms reader fd missing after lookup")
	}
	msFD := ms.dataFile
	msOpens := ms.OpenCount()
	ms.markTailDirtyLocked()
	if ms.dataFile != msFD || ms.OpenCount() != msOpens {
		t.Fatal("member-summary sidecar reopened or replaced fd on tail dirty")
	}
}
