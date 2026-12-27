package inboxview_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

type memoTestItem struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	UpdatedAt  time.Time  `json:"updated_at"`
	DoneAt     *time.Time `json:"done_at,omitempty"`
	Chain      []string   `json:"chain,omitempty"`
	ChainCount int        `json:"chain_count,omitempty"`
}

func cloneMemoTestItem(it *memoTestItem) memoTestItem {
	cp := *it
	if it.DoneAt != nil {
		d := *it.DoneAt
		cp.DoneAt = &d
	}
	cp.Chain = append([]string(nil), it.Chain...)
	return cp
}

func leanMemoTestItem(c *memoTestItem) *memoTestItem {
	trimmed, count, ok := inboxview.LeanChain(c.DoneAt != nil, c.Chain)
	if !ok {
		return nil
	}
	l := *c
	l.Chain, l.ChainCount = trimmed, count
	return &l
}

func TestListMemoConcurrentInFlightForgetDoesNotBackfillStaleBytes(t *testing.T) {
	var mu sync.Mutex
	var memo inboxview.ListMemo[memoTestItem]
	now := time.Unix(1_700_000_000, 0).UTC()
	shape := inboxview.NewShape(true, false, false, false, i18n.En)

	item := &memoTestItem{ID: "row-1", Title: "v1", UpdatedAt: now}
	items := map[string]*memoTestItem{item.ID: item}

	// Reader A reserves row-1 while holding the lock, then pauses before Commit.
	readerAReserved := make(chan struct{})
	writerDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		read := inboxview.StartRead(false)
		var hints inboxview.Hints
		mu.Lock()
		if _, _, hit := memo.LookupList(read, shape, len(items), now.Add(-time.Hour), &hints); hit {
			mu.Unlock()
			t.Errorf("unexpected initial list cache hit")
			return
		}
		batch := memo.BeginBatch(len(items), len(items), false)
		read.Observe(item.ID, "mail", nil)
		memo.Reserve(batch, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
		mu.Unlock()

		close(readerAReserved)
		<-writerDone

		ids, out, encoded, ok := batch.Encode(true, read, &hints, leanMemoTestItem)
		if !ok {
			t.Errorf("reader A encode failed")
			return
		}
		mu.Lock()
		memo.Commit(encoded, batch.Misses(), read, ids, out, &hints)
		mu.Unlock()
	}()

	<-readerAReserved
	// Writer mutates item and forgets it while Reader A is in flight.
	mu.Lock()
	item.Title = "v2"
	memo.Forget(item.ID)
	mu.Unlock()
	close(writerDone)
	wg.Wait()

	// Next read must miss both Current and kept, encoding "v2" instead of stale "v1".
	readB := inboxview.StartRead(false)
	var hints inboxview.Hints
	mu.Lock()
	if _, _, hit := memo.LookupList(readB, shape, len(items), now.Add(-time.Hour), &hints); hit {
		mu.Unlock()
		t.Fatal("stale reader A poisoned Current after Forget")
	}
	batchB := memo.BeginBatch(len(items), len(items), false)
	memo.Reserve(batchB, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	if batchB.Misses() != 1 {
		mu.Unlock()
		t.Fatalf("expected cache miss after in-flight Forget, got misses=%d", batchB.Misses())
	}
	mu.Unlock()

	ids, out, encoded, ok := batchB.Encode(true, readB, &hints, leanMemoTestItem)
	if !ok || len(out) != 1 || !bytes.Contains(out[0], []byte(`"title":"v2"`)) {
		t.Fatalf("unexpected fresh encoding: ok=%v out=%q", ok, out)
	}
	mu.Lock()
	memo.Commit(encoded, batchB.Misses(), readB, ids, out, &hints)
	mu.Unlock()

	// Subsequent read hits kept with "v2" and 0 misses.
	mu.Lock()
	batchC := memo.BeginBatch(len(items), len(items), false)
	memo.Reserve(batchC, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	mu.Unlock()
	if batchC.Misses() != 0 {
		t.Fatalf("expected cache hit on v2, got misses=%d", batchC.Misses())
	}
	_, outC, _, ok := batchC.Encode(false, nil, nil, leanMemoTestItem)
	if !ok || !bytes.Contains(outC[0], []byte(`"title":"v2"`)) {
		t.Fatalf("cached bytes not v2: %q", outC)
	}
}

func TestListMemoSupersedingReservationTokenWins(t *testing.T) {
	var mu sync.Mutex
	var memo inboxview.ListMemo[memoTestItem]
	now := time.Unix(1_700_000_000, 0).UTC()
	item := &memoTestItem{ID: "row-1", Title: "v1", UpdatedAt: now}

	// Reader 1 reserves token 1 for "v1".
	mu.Lock()
	batch1 := memo.BeginBatch(1, 1, false)
	memo.Reserve(batch1, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	mu.Unlock()

	// Writer mutates to "v2", forgets, and Reader 2 reserves token 2 before Reader 1 commits.
	mu.Lock()
	item.Title = "v2"
	memo.Forget(item.ID)
	batch2 := memo.BeginBatch(1, 1, false)
	memo.Reserve(batch2, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	mu.Unlock()

	// Reader 1 encodes and commits first — its older token must NOT overwrite Reader 2's slot.
	ids1, out1, enc1, ok1 := batch1.Encode(false, nil, nil, leanMemoTestItem)
	if !ok1 {
		t.Fatal("batch1 encode failed")
	}
	mu.Lock()
	memo.Commit(enc1, batch1.Misses(), nil, ids1, out1, nil)
	mu.Unlock()

	// Reader 2 commits its newer token 2 — must succeed and install "v2".
	ids2, out2, enc2, ok2 := batch2.Encode(false, nil, nil, leanMemoTestItem)
	if !ok2 {
		t.Fatal("batch2 encode failed")
	}
	mu.Lock()
	memo.Commit(enc2, batch2.Misses(), nil, ids2, out2, nil)
	batch3 := memo.BeginBatch(1, 1, false)
	memo.Reserve(batch3, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	mu.Unlock()

	if batch3.Misses() != 0 {
		t.Fatalf("expected hit from reader 2 commit, got misses=%d", batch3.Misses())
	}
	_, out3, _, ok := batch3.Encode(false, nil, nil, leanMemoTestItem)
	if !ok || !bytes.Contains(out3[0], []byte(`"title":"v2"`)) {
		t.Fatalf("older token overwrote newer reservation: %q", out3)
	}
}

func TestListMemoConcurrentReadersAndWritersRace(t *testing.T) {
	var mu sync.Mutex
	var memo inboxview.ListMemo[memoTestItem]
	now := time.Unix(1_700_000_000, 0).UTC()
	done := now.Add(-time.Minute)
	items := map[string]*memoTestItem{
		"a": {ID: "a", Title: "a0", UpdatedAt: now},
		"b": {ID: "b", Title: "b0", UpdatedAt: now.Add(-time.Second), DoneAt: &done, Chain: []string{"c1", "c2", "c3"}},
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for r := range 4 {
		lean := r%2 == 1
		wg.Add(1)
		go func(lean bool) {
			defer wg.Done()
			<-start
			for range 40 {
				mu.Lock()
				batch := memo.BeginBatch(len(items), len(items), lean)
				for _, it := range items {
					memo.Reserve(batch, it.ID, it, it.UpdatedAt, cloneMemoTestItem, nil)
				}
				memo.Sweep(items)
				mu.Unlock()
				ids, out, enc, ok := batch.Encode(true, nil, nil, leanMemoTestItem)
				if !ok {
					t.Errorf("encode failed")
					return
				}
				if batch.NeedsCommit(nil) {
					mu.Lock()
					memo.Commit(enc, batch.Misses(), nil, ids, out, nil)
					mu.Unlock()
				}
				runtime.Gosched()
			}
		}(lean)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 1; i <= 40; i++ {
			mu.Lock()
			items["a"].Title = fmt.Sprintf("a%d", i)
			memo.Forget("a")
			if i%5 == 0 {
				// Replace pointer under same ID without explicit Forget.
				items["b"] = &memoTestItem{
					ID: "b", Title: fmt.Sprintf("b%d", i),
					UpdatedAt: now.Add(-time.Second), DoneAt: &done,
					Chain: []string{"c1", "c2", fmt.Sprintf("c%d", i)},
				}
			}
			mu.Unlock()
			runtime.Gosched()
		}
	}()
	close(start)
	wg.Wait()

	// Final read must see latest titles for both items.
	mu.Lock()
	batch := memo.BeginBatch(len(items), len(items), true)
	for _, it := range items {
		memo.Reserve(batch, it.ID, it, it.UpdatedAt, cloneMemoTestItem, nil)
	}
	mu.Unlock()
	_, out, _, ok := batch.Encode(false, nil, nil, leanMemoTestItem)
	if !ok || len(out) != 2 {
		t.Fatalf("final encode failed: ok=%v len=%d", ok, len(out))
	}
	joined := bytes.Join(out, []byte("\n"))
	if !bytes.Contains(joined, []byte(`"title":"a40"`)) || !bytes.Contains(joined, []byte(`"title":"b40"`)) {
		t.Fatalf("final cached view stale: %s", joined)
	}
}

func TestLeanChainAndMemoFullVsLeanBytes(t *testing.T) {
	if _, _, ok := inboxview.LeanChain(false, []string{"a", "b", "c"}); ok {
		t.Fatal("open item must not be trimmed")
	}
	if _, _, ok := inboxview.LeanChain(true, []string{"a"}); ok {
		t.Fatal("done item with single entry must not be trimmed")
	}
	if _, _, ok := inboxview.LeanChain[string](true, nil); ok {
		t.Fatal("done item with empty chain must not be trimmed")
	}
	trimmed, count, ok := inboxview.LeanChain(true, []string{"a", "b", "c"})
	if !ok || count != 3 || len(trimmed) != 1 || trimmed[0] != "c" {
		t.Fatalf("LeanChain = (%v, %d, %v), want ([c], 3, true)", trimmed, count, ok)
	}

	var memo inboxview.ListMemo[memoTestItem]
	now := time.Unix(1_700_000_000, 0).UTC()
	done := now.Add(-time.Minute)
	item := &memoTestItem{ID: "done-1", Title: "filed", UpdatedAt: now, DoneAt: &done, Chain: []string{"a", "b", "c"}}

	// First encode as full caches both full and lean bytes.
	bFull := memo.BeginBatch(1, 1, false)
	memo.Reserve(bFull, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	ids, fullOut, enc, ok := bFull.Encode(false, nil, nil, leanMemoTestItem)
	if !ok {
		t.Fatal("full encode failed")
	}
	memo.Commit(enc, bFull.Misses(), nil, ids, fullOut, nil)
	if got := memo.TakeEncoded(); got != 1 {
		t.Fatalf("TakeEncoded = %d, want 1", got)
	}

	// Subsequent lean read hits the cache with 0 misses and returns trimmed chain.
	bLean := memo.BeginBatch(1, 1, true)
	memo.Reserve(bLean, item.ID, item, item.UpdatedAt, cloneMemoTestItem, nil)
	if bLean.Misses() != 0 {
		t.Fatalf("lean read missed cache: misses=%d", bLean.Misses())
	}
	_, leanOut, _, ok := bLean.Encode(false, nil, nil, leanMemoTestItem)
	if !ok {
		t.Fatal("lean encode failed")
	}
	var fullDecoded, leanDecoded memoTestItem
	if err := json.Unmarshal(fullOut[0], &fullDecoded); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(leanOut[0], &leanDecoded); err != nil {
		t.Fatal(err)
	}
	if len(fullDecoded.Chain) != 3 || fullDecoded.ChainCount != 0 {
		t.Fatalf("full decoded = %+v", fullDecoded)
	}
	if len(leanDecoded.Chain) != 1 || leanDecoded.Chain[0] != "c" || leanDecoded.ChainCount != 3 {
		t.Fatalf("lean decoded = %+v", leanDecoded)
	}

	// Mutating without Forget must be caught by VerifyKept + VerifyListed.
	var v inboxview.Verification
	item.Chain = append(item.Chain, "d")
	memo.VerifyKept(map[string]*memoTestItem{item.ID: item}, func(it *memoTestItem, raw, lean []byte) {
		inboxview.VerifyListed(&v, it.ID, raw, lean, cloneMemoTestItem(it), leanMemoTestItem)
	})
	if notes := v.Taken(); len(notes) != 2 {
		t.Fatalf("VerifyKept found %d stale notes, want 2 (full and lean)", len(notes))
	}
}

func TestKeepWithoutFoldedNoise(t *testing.T) {
	tests := []struct {
		name        string
		hasHandoffs bool
		status, now string
		want        bool
	}{
		{"folded noise omitted", false, "noise", "folded", false},
		{"folded noise with handoffs kept", true, "noise", "folded", true},
		{"non-folded noise kept", false, "noise", "needs_you", true},
		{"action folded kept", false, "action", "folded", true},
	}
	for _, tc := range tests {
		if got := inboxview.KeepWithoutFoldedNoise(tc.hasHandoffs, tc.status, tc.now); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDoneCutAndShowsBoundaries(t *testing.T) {
	type item struct {
		id, mergedInto string
		doneAt         *time.Time
		connector      bool
	}
	cutoff := time.Unix(1_700_000_000, 0).UTC()
	atExact := cutoff
	atBefore := cutoff.Add(-time.Nanosecond)
	atT1 := cutoff.Add(10 * time.Second)
	atT2 := cutoff.Add(20 * time.Second)

	items := map[string]*item{
		"open":       {id: "open"},
		"merged":     {id: "merged", mergedInto: "open"},
		"old":        {id: "old", doneAt: &atBefore},
		"exact":      {id: "exact", doneAt: &atExact},
		"tie-a":      {id: "tie-a", doneAt: &atT1},
		"tie-b":      {id: "tie-b", doneAt: &atT1},
		"newest":     {id: "newest", doneAt: &atT2},
		"conn-newer": {id: "conn-newer", doneAt: &atT2, connector: true},
	}
	inspect := func(it *item) (string, *time.Time, bool) { return it.id, it.doneAt, it.connector }

	// Limit >= qualifying count -> zero cut.
	if cut := inboxview.ComputeDoneCut(items, cutoff, true, 5, inspect); !cut.IsZero() {
		t.Fatalf("expected zero cut when n <= limit, got non-zero")
	}

	// With all=true and limit=3: newest, conn-newer (tie at T2: "newest" > "conn-newer" DESC), then tie-b (> tie-a DESC).
	cutAll := inboxview.ComputeDoneCut(items, cutoff, true, 3, inspect)
	if cutAll.IsZero() {
		t.Fatal("expected non-zero cut for limit=3")
	}
	wantAll := map[string]bool{
		"open":       true,
		"merged":     false,
		"old":        false,
		"exact":      false,
		"tie-a":      false,
		"tie-b":      true,
		"newest":     true,
		"conn-newer": true,
	}
	for id, it := range items {
		if got := cutAll.Shows(it.id, it.mergedInto, it.doneAt, it.connector, cutoff, true); got != wantAll[id] {
			t.Errorf("all=true Shows(%s) = %v, want %v", id, got, wantAll[id])
		}
	}

	// With all=false and limit=3: conn-newer excluded, so qualifying are newest, tie-b, tie-a, exact (4 > 3) -> cut is tie-a.
	cutNoConn := inboxview.ComputeDoneCut(items, cutoff, false, 3, inspect)
	if !cutNoConn.Shows("tie-a", "", &atT1, false, cutoff, false) {
		t.Fatal("all=false limit=3 should include tie-a once connector row is excluded")
	}
	if cutNoConn.Shows("conn-newer", "", &atT2, true, cutoff, false) {
		t.Fatal("all=false must hide connector items")
	}
	if cutNoConn.Shows("exact", "", &atExact, false, cutoff, false) {
		t.Fatal("all=false limit=3 should drop exact (4th newest)")
	}
	// Exact cutoff boundary is included when no cut drops it.
	if !(inboxview.DoneCut{}).Shows("exact", "", &atExact, false, cutoff, true) {
		t.Fatal("item done at exact cutoff must be visible")
	}
	if (inboxview.DoneCut{}).Shows("old", "", &atBefore, false, cutoff, true) {
		t.Fatal("item done before cutoff must be hidden")
	}
}

func TestFindLarkDuplicatesProjectionRules(t *testing.T) {
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	const first = "@Alex Could you check the upload report?"
	const second = "The second line identifies which report."
	cliCtx := "Preamble" + inboxread.LarkCurrentMessages + "[" + at.Format(time.RFC3339) + "] Jamie（@了我）: " +
		first + "[害羞]\n" + second + inboxread.LarkBackground + "Earlier activity."

	makePair := func() (cli, other inboxview.LarkDuplicateCandidate) {
		cli = inboxview.NewLarkDuplicateCandidate(
			"larkcli:1", "larkcli", "mention", "Project group", "Jamie", "om_1",
			first+"[害羞]", cliCtx, at,
			[]connector.Tag{
				{Key: connector.TagChat, Value: "oc_1", Name: "Project group"},
				{Key: connector.TagSender, Value: "ou_1", Name: "Jamie"},
			},
			true, true, true, false,
		)
		other = inboxview.NewLarkDuplicateCandidate(
			"larkx:1", "larkx", "mention", "Project group", "Jamie", "1234",
			first+"[表情]\n"+second, "Jamie: "+first+"[表情]\n"+second, at.Add(40*time.Second),
			[]connector.Tag{
				{Key: connector.TagChat, Value: "5678", Name: "Project group"},
				{Key: connector.TagSender, Value: "9012", Name: "Jamie"},
			},
			true, true, true, false,
		)
		return cli, other
	}

	run := func(all bool, cands ...inboxview.LarkDuplicateCandidate) inboxview.LarkDuplicates {
		m := make(map[string]*inboxview.LarkDuplicateCandidate, len(cands))
		for i := range cands {
			c := cands[i]
			m[fmt.Sprintf("k%d", i)] = &c
		}
		return inboxview.FindLarkDuplicates(m, all, func(c *inboxview.LarkDuplicateCandidate) (inboxview.LarkDuplicateCandidate, bool) {
			return *c, true
		})
	}

	cli, other := makePair()
	dups := run(true, cli, other)
	if !dups.Hidden("larkcli:1") || dups.Hidden("larkx:1") {
		t.Fatalf("expected larkcli:1 hidden and larkx:1 visible")
	}
	rel, ok := dups.Related("larkx:1")
	if !ok || rel.ID() != "larkcli:1" || rel.Title() != "Project group" || rel.Source() != "larkcli" {
		t.Fatalf("unexpected related ref: ok=%v rel=(%s,%s,%s)", ok, rel.ID(), rel.Title(), rel.Source())
	}

	// all=false skips deduplication completely.
	if d := run(false, cli, other); d.Hidden("larkcli:1") {
		t.Fatal("all=false must not hide duplicates")
	}

	// Ambiguous same-minute duplicate stays visible.
	other2 := inboxview.NewLarkDuplicateCandidate(
		"larkx:2", "larkx", "mention", "Project group", "Jamie", "5678",
		first+"[表情]\n"+second, "Jamie: "+first+"[表情]\n"+second, at.Add(45*time.Second),
		[]connector.Tag{
			{Key: connector.TagChat, Value: "5678", Name: "Project group"},
			{Key: connector.TagSender, Value: "9012", Name: "Jamie"},
		},
		true, true, true, false,
	)
	if d := run(true, cli, other, other2); d.Hidden("larkcli:1") {
		t.Fatal("ambiguous match must remain visible")
	}

	// CLI-only reply route stays visible.
	noReplyOther := inboxview.NewLarkDuplicateCandidate(
		"larkx:1", "larkx", "mention", "Project group", "Jamie", "1234",
		first+"[表情]\n"+second, "Jamie: "+first+"[表情]\n"+second, at.Add(40*time.Second),
		[]connector.Tag{
			{Key: connector.TagChat, Value: "5678", Name: "Project group"},
			{Key: connector.TagSender, Value: "9012", Name: "Jamie"},
		},
		false, true, true, false,
	)
	if d := run(true, cli, noReplyOther); d.Hidden("larkcli:1") {
		t.Fatal("CLI row with exclusive reply route must remain visible")
	}

	// CLI action vs open non-action survivor stays visible, whereas done survivor still hides CLI.
	openNonAction := inboxview.NewLarkDuplicateCandidate(
		"larkx:1", "larkx", "mention", "Project group", "Jamie", "1234",
		first+"[表情]\n"+second, "Jamie: "+first+"[表情]\n"+second, at.Add(40*time.Second),
		[]connector.Tag{
			{Key: connector.TagChat, Value: "5678", Name: "Project group"},
			{Key: connector.TagSender, Value: "9012", Name: "Jamie"},
		},
		true, false, true, false,
	)
	if d := run(true, cli, openNonAction); d.Hidden("larkcli:1") {
		t.Fatal("CLI action must remain visible when open survivor is not action")
	}
	doneNonAction := inboxview.NewLarkDuplicateCandidate(
		"larkx:1", "larkx", "mention", "Project group", "Jamie", "1234",
		first+"[表情]\n"+second, "Jamie: "+first+"[表情]\n"+second, at.Add(40*time.Second),
		[]connector.Tag{
			{Key: connector.TagChat, Value: "5678", Name: "Project group"},
			{Key: connector.TagSender, Value: "9012", Name: "Jamie"},
		},
		true, false, false, false,
	)
	if d := run(true, cli, doneNonAction); !d.Hidden("larkcli:1") {
		t.Fatal("CLI duplicate should still be hidden once survivor is done")
	}

	// CLI with separately managed work (keepOwnRow=true) stays visible.
	managedCLI := inboxview.NewLarkDuplicateCandidate(
		"larkcli:1", "larkcli", "mention", "Project group", "Jamie", "om_1",
		first+"[害羞]", cliCtx, at,
		[]connector.Tag{
			{Key: connector.TagChat, Value: "oc_1", Name: "Project group"},
			{Key: connector.TagSender, Value: "ou_1", Name: "Jamie"},
		},
		true, true, true, true,
	)
	if d := run(true, managedCLI, other); d.Hidden("larkcli:1") {
		t.Fatal("separately managed CLI row must remain visible")
	}
}
