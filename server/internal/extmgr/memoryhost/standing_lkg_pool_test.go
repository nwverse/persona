package memoryhost

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	poolEntries       = 25000
	poolPageEntries   = 200
	poolStandingCount = 17
)

type fullPoolCaller struct {
	mu          sync.Mutex
	pages       map[string]json.RawMessage
	firstDelay  time.Duration
	laterDelay  time.Duration
	firstCalls  atomic.Int64
	laterCalls  atomic.Int64
	firstPageNS atomic.Int64
}

func newFullPoolCaller(t *testing.T) *fullPoolCaller {
	t.Helper()
	c := &fullPoolCaller{pages: make(map[string]json.RawMessage), laterDelay: 3 * time.Millisecond}
	standing := make([]string, poolStandingCount)
	for i := range standing {
		standing[i] = fmt.Sprintf("standing-%02d", i)
	}
	for start := 0; start < poolEntries; start += poolPageEntries {
		end := min(start+poolPageEntries, poolEntries)
		page := wire.MemoryEntriesResult{Tagged: true, StandingFirst: true, HasMore: end < poolEntries}
		if page.HasMore {
			page.After = fmt.Sprintf("page-%d", start/poolPageEntries+1)
		}
		for n := start; n < end; n++ {
			if n < poolStandingCount {
				page.Entries = append(page.Entries, wire.MemoryEntry{
					ID: fmt.Sprintf("standing-%02d", n), Text: fmt.Sprintf("qa: standing rule %02d", n),
					Status: "active", Standing: true, Domain: "work",
				})
				continue
			}
			page.Entries = append(page.Entries, wire.MemoryEntry{
				ID: fmt.Sprintf("fact-%05d", n), Text: fmt.Sprintf("qa: dynamic fact %05d", n),
				Status: "active", Domain: "work",
			})
		}
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		after := ""
		if start > 0 {
			after = fmt.Sprintf("page-%d", start/poolPageEntries)
		}
		c.pages[after] = raw
	}
	return c
}

func (c *fullPoolCaller) setFirstDelay(d time.Duration) {
	c.mu.Lock()
	c.firstDelay = d
	c.mu.Unlock()
}

func (c *fullPoolCaller) setLaterDelay(d time.Duration) {
	c.mu.Lock()
	c.laterDelay = d
	c.mu.Unlock()
}

// downgradeAndClearStanding simulates an older or still-building plugin: the
// first page omits the readiness promise and contains no standing rows.
func (c *fullPoolCaller) downgradeAndClearStanding(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var page wire.MemoryEntriesResult
	if err := json.Unmarshal(c.pages[""], &page); err != nil {
		t.Fatal(err)
	}
	page.StandingFirst = false
	entries := page.Entries[:0]
	for _, entry := range page.Entries {
		if !entry.Standing {
			entries = append(entries, entry)
		}
	}
	page.Entries = entries
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	c.pages[""] = raw
}

func (c *fullPoolCaller) removeStanding(t *testing.T, id string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var page wire.MemoryEntriesResult
	if err := json.Unmarshal(c.pages[""], &page); err != nil {
		t.Fatal(err)
	}
	entries := page.Entries[:0]
	removed := false
	for _, entry := range page.Entries {
		if entry.ID == id {
			removed = true
			continue
		}
		entries = append(entries, entry)
	}
	if !removed {
		t.Fatalf("standing id %q not found", id)
	}
	page.Entries = entries
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	c.pages[""] = raw
}

func (c *fullPoolCaller) Call(ctx context.Context, method string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	if method != "memory.entries" {
		return fmt.Errorf("unexpected method %s", method)
	}
	c.mu.Lock()
	raw, ok := c.pages[p.After]
	delay := c.laterDelay
	if p.After == "" {
		delay = c.firstDelay
	}
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown cursor %q", p.After)
	}
	started := time.Now()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	if p.After == "" {
		c.firstCalls.Add(1)
		elapsed := time.Since(started).Nanoseconds()
		for {
			old := c.firstPageNS.Load()
			if elapsed <= old || c.firstPageNS.CompareAndSwap(old, elapsed) {
				break
			}
		}
	} else {
		c.laterCalls.Add(1)
	}
	*(out.(*json.RawMessage)) = raw
	return nil
}

func expectedPoolStandings(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("standing-%02d", i)
	}
	return ids
}

func sortedIDs(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}

func TestStandingLKG25kPool100RoundsAndInvalidation(t *testing.T) {
	h, hp, _, _, log, advance := newLKGTestService(t)
	pool := newFullPoolCaller(t)
	h.sources.tracker.openCaller = func(string) Caller { return pool }
	bounds := memoryTestBounds()
	bounds.CallTimeout = 2 * time.Second
	bounds.ReadTimeout = 10 * time.Second
	ctx := assistantwire.WithStandingMemoryRead(t.Context())

	read := func(timeout time.Duration) ([]string, error) {
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return readLKGStandingBounds(readCtx, h, bounds)
	}
	assertRound := func(t *testing.T, ids []string, err error, want []string) {
		t.Helper()
		if err != nil {
			t.Fatalf("standing read: %v", err)
		}
		if fmt.Sprint(sortedIDs(ids)) != fmt.Sprint(want) {
			t.Fatalf("standing ids mismatch: got %v want %v", ids, want)
		}
	}
	runRounds := func(t *testing.T, rounds int, timeout time.Duration, want []string) (empty int) {
		t.Helper()
		for range rounds {
			ids, err := read(timeout)
			if len(ids) == 0 {
				empty++
			}
			if err != nil {
				t.Fatalf("fault round failed: %v", err)
			}
			assertRound(t, ids, err, want)
		}
		return empty
	}

	want17 := expectedPoolStandings(17)
	pool.setFirstDelay(2 * time.Millisecond)
	empty := runRounds(t, 100, 250*time.Millisecond, want17)
	t.Logf("healthy: rounds=100 empty=%d first_page_max_ms=%d later_pages=%d", empty, pool.firstPageNS.Load()/int64(time.Millisecond), pool.laterCalls.Load())
	if empty != 0 || pool.laterCalls.Load() != 0 {
		t.Fatalf("healthy prefix scan: empty=%d later pages=%d", empty, pool.laterCalls.Load())
	}

	pool.setFirstDelay(260 * time.Millisecond)
	empty = runRounds(t, 100, 20*time.Millisecond, want17)
	t.Logf("busy: rounds=100 empty=%d first_page_max_ms=%d later_pages=%d", empty, pool.firstPageNS.Load()/int64(time.Millisecond), pool.laterCalls.Load())
	if empty != 0 {
		t.Fatalf("busy rounds with valid LKG had %d empty rounds", empty)
	}
	h.sources.tracker.lkg.waitIdle()

	// Cold start: one unavoidable fail-closed miss before the detached prefix
	// read publishes, then 100 complete rounds with the slow first page.
	coldH, _, _, _, coldLog, _ := newLKGTestService(t)
	coldPool := newFullPoolCaller(t)
	coldPool.setFirstDelay(260 * time.Millisecond)
	coldH.sources.tracker.openCaller = func(string) Caller { return coldPool }
	coldRead := func() ([]string, error) {
		readCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		return readLKGStandingBounds(readCtx, coldH, bounds)
	}
	if ids, err := coldRead(); err == nil || len(ids) != 0 {
		t.Fatalf("cold start did not fail closed: ids=%v err=%v", ids, err)
	}
	coldLog.waitFor(t, "standing_lkg_refresh_stored")
	empty = 0
	for range 100 {
		ids, err := coldRead()
		if len(ids) == 0 {
			empty++
		}
		assertRound(t, ids, err, want17)
	}
	t.Logf("cold: pre_refill_empty=1 post_refill_rounds=100 post_refill_empty=%d first_page_max_ms=%d", empty, coldPool.firstPageNS.Load()/int64(time.Millisecond))
	if empty != 0 {
		t.Fatalf("cold recovery had %d empty rounds", empty)
	}
	coldH.sources.tracker.lkg.waitIdle()

	invalidateAndRecover := func(t *testing.T, reason string, invalidate func(), want []string) {
		t.Helper()
		h.sources.tracker.lkg.waitIdle()
		log.drain()
		invalidate()
		log.drain()
		if ids, err := read(20 * time.Millisecond); err == nil || len(ids) != 0 {
			t.Fatalf("%s: first read after invalidation ids=%v err=%v, want empty", reason, ids, err)
		}
		log.drain()
		log.waitFor(t, "standing_lkg_refresh_stored")
		empty = runRounds(t, 100, 20*time.Millisecond, want)
		t.Logf("%s: immediate_empty=1 recovered_rounds=100 empty=%d first_page_max_ms=%d", reason, empty, pool.firstPageNS.Load()/int64(time.Millisecond))
		if empty != 0 {
			t.Fatalf("%s recovery had %d empty rounds", reason, empty)
		}
	}

	invalidateAndRecover(t, "memory.changed", func() {
		p := h.sources.registry.SnapshotExact("qa-memory")
		h.sources.Changed(h.sources.lookup("qa-memory"), p, nil)
	}, want17)

	invalidateAndRecover(t, "ttl", func() { advance(standingLKGMaxAge + time.Minute) }, want17)

	pool.removeStanding(t, "standing-00")
	want16 := expectedPoolStandings(17)[1:]
	invalidateAndRecover(t, "withdraw", func() {
		p := h.sources.registry.SnapshotExact("qa-memory")
		h.sources.Changed(h.sources.lookup("qa-memory"), p, nil)
	}, want16)

	// A downgraded/not-ready plugin omits standing_first and answers zero
	// standing rows. With a valid LKG those zeros must not overwrite it; after
	// an explicit invalidation the same response must stay empty and unready.
	pool.downgradeAndClearStanding(t)
	pool.setLaterDelay(0)
	protectedEmpty := 0
	for range 100 {
		ids, err := read(10 * time.Second)
		if err != nil {
			t.Fatalf("undeclared zero with valid LKG: %v", err)
		}
		if len(ids) == 0 {
			protectedEmpty++
		}
		assertRound(t, ids, err, want16)
	}
	status := h.sources.StandingInstallation(h.sources.registry.SnapshotExact("qa-memory"))
	if !status.StandingReady || status.StandingEntries != len(want16) {
		t.Fatalf("undeclared zero overwrote confirmed LKG: %+v", status)
	}
	t.Logf("undeclared_with_lkg: rounds=100 empty=%d protected_snapshots=100 ready=%t entries=%d", protectedEmpty, status.StandingReady, status.StandingEntries)
	if protectedEmpty != 0 {
		t.Fatalf("undeclared zero caused %d empty rounds with valid LKG", protectedEmpty)
	}

	p := h.sources.registry.SnapshotExact("qa-memory")
	h.sources.Changed(h.sources.lookup("qa-memory"), p, nil)
	unreadyEmpty := 0
	for range 100 {
		ids, err := read(10 * time.Second)
		if err == nil || len(ids) != 0 {
			t.Fatalf("undeclared zero without LKG: ids=%v err=%v", ids, err)
		}
		if len(ids) == 0 {
			unreadyEmpty++
		}
	}
	status = h.sources.StandingInstallation(p)
	if status.StandingReady || status.StandingEntries != 0 {
		t.Fatalf("undeclared zero marked readiness: %+v", status)
	}
	t.Logf("undeclared_without_lkg: rounds=100 empty=%d ready=%t", unreadyEmpty, status.StandingReady)
	if unreadyEmpty != 100 {
		t.Fatalf("undeclared no-LKG empty rounds = %d, want 100", unreadyEmpty)
	}

	// A moved permission/settings epoch must never fall back, even while the
	// provider remains healthy and 100 further turns ask for the old scope.
	h.sources.tracker.lkg.waitIdle()
	hp.epoch.Add(1)
	permissionEmpty := 0
	for range 100 {
		ids, err := read(20 * time.Millisecond)
		if err == nil || len(ids) != 0 {
			t.Fatalf("permission epoch change replayed ids=%v err=%v", ids, err)
		}
		if len(ids) == 0 {
			permissionEmpty++
		}
	}
	t.Logf("permission: rounds=100 stripped_empty=%d", permissionEmpty)
	if permissionEmpty != 100 {
		t.Fatalf("permission empty rounds = %d, want 100", permissionEmpty)
	}
}

func TestStandingFirstDeclarationControlsEarlyStop(t *testing.T) {
	bounds := memoryTestBounds()
	page := func(standingFirst, hasMore bool) json.RawMessage {
		result := wire.MemoryEntriesResult{
			Tagged: true, HasMore: hasMore, StandingFirst: standingFirst,
			Entries: []wire.MemoryEntry{
				{ID: "rule-a", Text: "rule", Status: "active", Standing: true},
				{ID: "fact-b", Text: "fact", Status: "active"},
			},
		}
		if hasMore {
			result.After = "next"
		}
		raw, _ := json.Marshal(result)
		return raw
	}
	for _, declared := range []bool{false, true} {
		caller := &fakeMemoryCaller{pages: map[string]json.RawMessage{
			"":     page(declared, true),
			"next": page(declared, false),
		}}
		p := &wire.MemoryEntriesParams{Contribution: "memory"}
		pages, _, err := readMemoryQueryForStanding(context.Background(), caller, p, bounds, nil, true)
		if err != nil {
			t.Fatalf("declared=%v: %v", declared, err)
		}
		wantPages := 2
		if declared {
			wantPages = 1
		}
		if len(pages) != wantPages || len(caller.asked) != wantPages {
			t.Fatalf("declared=%v: pages=%d asks=%v, want %d", declared, len(pages), caller.asked, wantPages)
		}
	}
}
