package memoryhost

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// standingLKGMaxAge bounds how long a healthy standing read may cover provider
// failures. Age is measured from that successful read, not refreshed by use.
const standingLKGMaxAge = 15 * time.Minute

var errMemoryLKGUnavailable = errors.New("no valid standing memory snapshot")
var errStandingFirstRequired = errors.New("memory source did not confirm a complete standing prefix")

// memoryReadError keeps the sanitized provider-facing log message while
// retaining the transport cause for narrow transient-failure classification.
type memoryReadError struct {
	message string
	cause   error
}

type memoryLKGInvalidation struct {
	key    memorySourceKey
	reason string
}

func (e *memoryReadError) Error() string { return e.message }
func (e *memoryReadError) Unwrap() error { return e.cause }

// standingLKGCache retains complete raw provider pages only for standing reads.
// The pages are immutable after publication; every assistant assembly still
// applies its current scene, applicability and permission selection.
type standingLKGCache struct {
	mu         sync.Mutex
	sources    map[memorySourceKey]*standingLKGSource
	refreshing map[memorySourceKey]*standingRefreshCall
	refreshWG  sync.WaitGroup
	closed     bool
}

type standingRefreshCall struct {
	cancel context.CancelFunc
}

type standingLKGSource struct {
	changeGen     uint64
	newestOrder   uint64
	publishOrder  uint64
	procGen       uint64
	settingsEpoch uint64
	snapshot      *standingLKGSnapshot
}

type standingLKGSnapshot struct {
	pages      []wire.MemoryEntriesResult
	drops      map[string]int
	purgeEpoch assistantwire.PolicyEpoch
	storedAt   time.Time
	entries    int
	standing   int
}

type standingLKGHit struct {
	pages    []wire.MemoryEntriesResult
	drops    map[string]int
	age      time.Duration
	entries  int
	standing int
	reason   string
	invalid  bool
	ok       bool
}

// begin records the read order and returns the change token that a successful
// result must carry to publish a snapshot.
func (c *standingLKGCache) begin(key memorySourceKey, procGen, settingsEpoch, order uint64) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.sourceLocked(key)
	if src.settingsEpoch != settingsEpoch {
		src.procGen, src.settingsEpoch = procGen, settingsEpoch
		src.newestOrder, src.publishOrder = 0, 0
		src.snapshot = nil
	} else if src.procGen != procGen {
		if src.procGen == 0 && procGen > 0 {
			// The same runtime completed its initial startup transition. Keep
			// the preheated snapshot and promote its generation.
			src.procGen = procGen
		} else {
			src.procGen = procGen
			src.newestOrder, src.publishOrder = 0, 0
			src.snapshot = nil
		}
	}
	if order > src.newestOrder {
		src.newestOrder = order
	}
	return src.changeGen
}

// beginRefresh starts the single background completion for one source. The
// caller owns cancel and must cancel it if ok is false.
func (c *standingLKGCache) beginRefresh(key memorySourceKey, startGen, settingsEpoch uint64, cancel context.CancelFunc) (token, published uint64, call *standingRefreshCall, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, 0, nil, false
	}
	src := c.sourceLocked(key)
	if src.settingsEpoch != settingsEpoch {
		src.procGen, src.settingsEpoch = startGen, settingsEpoch
		src.newestOrder, src.publishOrder = 0, 0
		src.snapshot = nil
	} else if startGen > 0 && src.procGen != startGen {
		src.procGen = startGen
		src.newestOrder, src.publishOrder = 0, 0
		src.snapshot = nil
	}
	if c.refreshing == nil {
		c.refreshing = map[memorySourceKey]*standingRefreshCall{}
	}
	if _, running := c.refreshing[key]; running {
		return 0, 0, nil, false
	}
	call = &standingRefreshCall{cancel: cancel}
	c.refreshing[key] = call
	c.refreshWG.Add(1)
	return src.changeGen, src.publishOrder, call, true
}

func (c *standingLKGCache) endRefresh(key memorySourceKey, call *standingRefreshCall) {
	c.mu.Lock()
	if c.refreshing[key] == call {
		delete(c.refreshing, key)
	}
	c.mu.Unlock()
	c.refreshWG.Done()
}

func (c *standingLKGCache) isRefreshing(keys []memorySourceKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range keys {
		if c.refreshing[key] != nil {
			return true
		}
	}
	return false
}

func (c *standingLKGCache) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	for key, call := range c.refreshing {
		call.cancel()
		delete(c.refreshing, key)
	}
	for _, src := range c.sources {
		src.changeGen++
		src.snapshot = nil
	}
	c.mu.Unlock()
}

func (c *standingLKGCache) waitIdle() { c.refreshWG.Wait() }

func (t *Tracker) bindLifetime(ctx context.Context) {
	if t == nil || ctx == nil {
		return
	}
	t.lifetimeOnce.Do(func() { context.AfterFunc(ctx, t.Close) })
}

// Close cancels detached refreshes and drops all snapshots at manager shutdown.
func (t *Tracker) Close() { t.lkg.close() }

// WaitIdle joins detached refreshes after cancellation or shutdown.
func (t *Tracker) WaitIdle() { t.lkg.waitIdle() }

func (ps *Sources) lifetimeContext() context.Context {
	if ps.parentCtx == nil {
		return context.Background()
	}
	return ps.parentCtx
}

func (ps *Sources) purgeRevisionValue() uint64 {
	if ps.purgeRevision != nil {
		return ps.purgeRevision()
	}
	return memorypurge.Revision()
}

func (c *standingLKGCache) readiness(keys []memorySourceKey, gen, epoch uint64, now time.Time) (ready bool, entries int, age time.Duration, refreshing bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(keys) == 0 || gen == 0 {
		return false, 0, 0, c.isRefreshingLocked(keys)
	}
	ready = true
	for _, key := range keys {
		if c.refreshing[key] != nil {
			refreshing = true
		}
		src := c.sources[key]
		if src == nil || src.procGen != gen || src.settingsEpoch != epoch {
			ready = false
			continue
		}
		if src.snapshot == nil {
			ready = false
			continue
		}
		snap := src.snapshot
		snapAge := now.Sub(snap.storedAt)
		if snapAge < 0 || snapAge > standingLKGMaxAge {
			src.snapshot = nil
			src.changeGen++
			if call := c.refreshing[key]; call != nil {
				call.cancel()
				delete(c.refreshing, key)
			}
			ready = false
			continue
		}
		entries += snap.standing
		if snapAge > age {
			age = snapAge
		}
	}
	return ready, entries, age, refreshing
}

func (c *standingLKGCache) isRefreshingLocked(keys []memorySourceKey) bool {
	for _, key := range keys {
		if c.refreshing[key] != nil {
			return true
		}
	}
	return false
}

// recordRefresh publishes a detached full read unless a newer foreground read
// published or confirmed empty, or a generation/change fence moved.
func (c *standingLKGCache) recordRefresh(key memorySourceKey, token, startGen, finalGen, settingsEpoch, publishedAtStart uint64, purgeEpoch assistantwire.PolicyEpoch, now time.Time, pages []wire.MemoryEntriesResult, drops map[string]int) (standing int, stale bool) {
	entries, standing := standingEntryCounts(pages)
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.sources[key]
	if src == nil || src.changeGen != token || finalGen == 0 || src.settingsEpoch != settingsEpoch ||
		src.publishOrder > publishedAtStart {
		return standing, true
	}
	switch {
	case startGen == 0:
		if src.procGen != 0 && src.procGen != finalGen {
			return standing, true
		}
		src.procGen = finalGen
	case finalGen != startGen || src.procGen != startGen:
		return standing, true
	}
	if !standingReadConfirmed(pages) {
		return standing, true
	}
	if standing == 0 {
		src.snapshot = nil
		return 0, false
	}
	src.snapshot = &standingLKGSnapshot{
		pages: standingPages(pages), drops: drops, purgeEpoch: purgeEpoch, storedAt: now,
		entries: entries, standing: standing,
	}
	return standing, false
}

// record publishes a successful complete read. A healthy read without any
// active standing entry is a confirmed empty result and clears the previous
// snapshot. Only the newest admitted read may publish or clear.
func (c *standingLKGCache) record(key memorySourceKey, token, procGen, settingsEpoch, order uint64, purgeEpoch assistantwire.PolicyEpoch, now time.Time, pages []wire.MemoryEntriesResult, drops map[string]int) (standing int, cleared bool) {
	entries, standing := standingEntryCounts(pages)
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.sources[key]
	if src == nil || src.changeGen != token || order == 0 || order != src.newestOrder ||
		src.procGen != procGen || src.settingsEpoch != settingsEpoch {
		return standing, false
	}
	if !standingReadConfirmed(pages) {
		// A downgraded or still-building provider has not confirmed that the
		// standing set is complete. Neither zero nor nonzero rows may replace
		// the last confirmed snapshot or its publication watermark.
		return standing, false
	}
	if standing == 0 {
		cleared = src.snapshot != nil
		src.snapshot = nil
		src.publishOrder = order
		return standing, cleared
	}
	src.publishOrder = order
	src.snapshot = &standingLKGSnapshot{
		pages: standingPages(pages), drops: drops, purgeEpoch: purgeEpoch, storedAt: now,
		entries: entries, standing: standing,
	}
	return standing, false
}

func (c *standingLKGCache) take(key memorySourceKey, procGen, settingsEpoch uint64, purgeEpoch assistantwire.PolicyEpoch, now time.Time) standingLKGHit {
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.sources[key]
	if src == nil || src.snapshot == nil {
		return standingLKGHit{reason: "missing"}
	}
	snap := src.snapshot
	invalidate := func(reason string) standingLKGHit {
		src.snapshot = nil
		src.changeGen++
		if call := c.refreshing[key]; call != nil {
			call.cancel()
			delete(c.refreshing, key)
		}
		return standingLKGHit{reason: reason, invalid: true}
	}
	if src.procGen != procGen {
		return invalidate("restart")
	}
	if src.settingsEpoch != settingsEpoch {
		return invalidate("scope")
	}
	if snap.purgeEpoch != purgeEpoch {
		return invalidate("purge")
	}
	age := now.Sub(snap.storedAt)
	if age < 0 || age > standingLKGMaxAge {
		// TTL does not move the content generation or cancel a detached
		// refresh already filling the gap: it may publish with its token.
		src.snapshot = nil
		return standingLKGHit{reason: "ttl", invalid: true}
	}
	return standingLKGHit{
		pages: snap.pages, drops: snap.drops, age: age,
		entries: snap.entries, standing: snap.standing, ok: true,
	}
}

// invalidateExtension rejects in-flight writes and drops snapshots for one
// extension, or for every extension when id is empty.
func (c *standingLKGCache) invalidateExtension(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	cleared := 0
	for key, src := range c.sources {
		if id != "" && key.extension != id {
			continue
		}
		src.changeGen++
		if call := c.refreshing[key]; call != nil {
			call.cancel()
			delete(c.refreshing, key)
		}
		if src.snapshot != nil {
			src.snapshot = nil
			cleared++
		}
	}
	return cleared
}

func (c *standingLKGCache) invalidateContribution(key memorySourceKey) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.sources[key]
	if src == nil {
		return 0
	}
	src.changeGen++
	if call := c.refreshing[key]; call != nil {
		call.cancel()
		delete(c.refreshing, key)
	}
	cleared := 0
	if src.snapshot != nil {
		src.snapshot = nil
		cleared = 1
	}
	return cleared
}

func (c *standingLKGCache) invalidateAll() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	cleared := 0
	for key, src := range c.sources {
		src.changeGen++
		if call := c.refreshing[key]; call != nil {
			call.cancel()
			delete(c.refreshing, key)
		}
		if src.snapshot != nil {
			src.snapshot = nil
			cleared++
		}
	}
	return cleared
}

func (c *standingLKGCache) sourceLocked(key memorySourceKey) *standingLKGSource {
	if c.sources == nil {
		c.sources = map[memorySourceKey]*standingLKGSource{}
	}
	src := c.sources[key]
	if src == nil {
		src = &standingLKGSource{}
		c.sources[key] = src
	}
	return src
}

func standingEntryCounts(pages []wire.MemoryEntriesResult) (active, standing int) {
	for _, page := range pages {
		for _, entry := range page.Entries {
			if !usableStandingEntry(entry) {
				continue
			}
			active++
			if entry.Standing {
				standing++
			}
		}
	}
	return active, standing
}

func usableStandingEntry(entry wire.MemoryEntry) bool {
	return entry.Status == "active" && strings.TrimSpace(entry.ID) != "" && strings.TrimSpace(entry.Text) != ""
}

// standingReadConfirmed requires the explicit readiness promise on both ends
// of the returned prefix. A missing/false field means the provider was
// downgraded or has not finished building its standing set.
func standingReadConfirmed(pages []wire.MemoryEntriesResult) bool {
	if len(pages) == 0 {
		return false
	}
	for _, page := range pages {
		if !page.StandingFirst {
			return false
		}
	}
	last := pages[len(pages)-1]
	return !last.HasMore || pageEndsStandingPrefix(last)
}

// standingPages copies only the standing rows. The fallback serves the
// standing channel, so dynamic entries never become retained in this cache.
func standingPages(pages []wire.MemoryEntriesResult) []wire.MemoryEntriesResult {
	out := make([]wire.MemoryEntriesResult, 0, len(pages))
	for _, page := range pages {
		entries := make([]wire.MemoryEntry, 0, len(page.Entries))
		for _, entry := range page.Entries {
			if entry.Standing && usableStandingEntry(entry) {
				entries = append(entries, entry)
			}
		}
		if len(entries) == 0 {
			continue
		}
		page.Entries = entries
		out = append(out, page)
	}
	return out
}

// transientMemoryReadError is deliberately narrow. Permission, purge, source
// generation and invalid-response failures must never replay a snapshot.
func transientMemoryReadError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrSourceBackoff) ||
		errors.Is(err, rpc.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) {
		return true
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}
	var temporary interface{ Temporary() bool }
	if errors.As(err, &temporary) && temporary.Temporary() {
		return true
	}
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case "timeout", "deadline_exceeded", "unavailable", "temporarily_unavailable":
			return true
		}
	}
	return false
}

func memoryReadLKGOnly(ctx context.Context) bool {
	return assistantwire.MemoryReadFlagsOf(ctx).LKGOnly
}

func memoryReadStanding(ctx context.Context) bool {
	return assistantwire.MemoryReadFlagsOf(ctx).Standing
}

type memoryLKGRefreshKey struct{}

func withMemoryLKGRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, memoryLKGRefreshKey{}, true)
}

func memoryLKGRefresh(ctx context.Context) bool {
	refresh, _ := ctx.Value(memoryLKGRefreshKey{}).(bool)
	return refresh
}

// refreshableMemoryReadError includes an internally canceled stand-in pass:
// its detached completion can still help later turns. Generation, grant and
// purge refusals remain non-refreshable.
func refreshableMemoryReadError(err error) bool {
	return err != nil && !errors.Is(err, ErrSourceBackoff) &&
		(errors.Is(err, context.Canceled) || transientMemoryReadError(err))
}

// StandingInstallation is the extension detail's memory_installation object
// plus process-local standing-read readiness for cutover checks.
type StandingInstallation = extwire.MemoryStandingInstallation

// maybeRefreshStandingLKG detaches a full read from the turn deadline when a
// foreground attempt failed. There is no timer or polling: at most one refresh
// per source runs after a failed turn, and later turns coalesce onto it.
func (ps *Sources) maybeRefreshStandingLKG(b MemoryReadBounds, target memoryEngineTarget, result memoryReadResult, ledger assistantwire.PurgeLedger, purgeRevision uint64, liveErr error) {
	if ps == nil || result.lkgOnly || !refreshableMemoryReadError(liveErr) {
		return
	}
	ps.startStandingRefresh(b, target, result, &ledger, purgeRevision)
}

func (ps *Sources) startStandingRefresh(b MemoryReadBounds, target memoryEngineTarget, result memoryReadResult, ledger *assistantwire.PurgeLedger, purgeRevision uint64) {
	key := memorySourceKey{extension: target.source.Extension, contribution: target.source.Contribution}
	timeout := b.ReadTimeout
	if timeout <= 0 {
		timeout = DefaultMemoryReadBounds().ReadTimeout
	}
	ctx, cancel := context.WithTimeout(ps.lifetimeContext(), timeout)
	if ps.lifetimeContext().Err() != nil {
		cancel()
		return
	}
	token, published, call, ok := ps.tracker.lkg.beginRefresh(key, result.generation, result.epoch, cancel)
	if !ok {
		cancel()
		return
	}
	if ps.logf != nil {
		ps.logf("memory: standing_lkg_refresh_started source=%s contribution=%s", key.extension, key.contribution)
	}
	go func() {
		defer cancel()
		defer ps.tracker.lkg.endRefresh(key, call)
		started := ps.tracker.clock()
		rctx := assistantwire.WithStandingMemoryRead(withMemoryLKGRefresh(ctx))
		st := memorypurge.StoreOf(ps.store)
		if ledger == nil && st != nil {
			loaded, err := memorypurge.Load(rctx, st)
			if err != nil || !ps.memoryPurgeReadAllowed(loaded, target) {
				return
			}
			ledger = &loaded
		}
		res := ps.readMemorySource(rctx, b, nil, nil, target)
		if res.read.Err != nil {
			if ps.logf != nil {
				ps.logf("memory: standing_lkg_refresh_failed source=%s contribution=%s duration_ms=%d",
					key.extension, key.contribution, ps.tracker.clock().Sub(started).Milliseconds())
			}
			return
		}
		if !ps.validMemoryRead(res) || res.generation == 0 || res.epoch != result.epoch ||
			(result.generation > 0 && res.generation != result.generation) {
			return
		}
		if ps.purgeRevisionValue() != purgeRevision {
			ps.tracker.fence(ps.purgeRevisionValue())
			return
		}
		if st != nil && ledger != nil {
			if err := memorypurge.Check(rctx, st, ledger.Epoch); err != nil {
				ps.tracker.lkg.invalidateContribution(key)
				if ps.logf != nil {
					ps.logf("memory: standing_lkg_invalidated source=%s contribution=%s reason=purge_unconfirmed", key.extension, key.contribution)
				}
				return
			}
		}
		if ps.purgeRevisionValue() != purgeRevision {
			ps.tracker.fence(ps.purgeRevisionValue())
			return
		}
		purgeEpoch := assistantwire.PolicyEpoch(0)
		if ledger != nil {
			purgeEpoch = ledger.Epoch
		}
		standing, stale := ps.tracker.lkg.recordRefresh(key, token, result.generation, res.generation, result.epoch, published,
			purgeEpoch, ps.tracker.clock(), res.read.Pages, res.read.Drops)
		if stale {
			if ps.logf != nil {
				ps.logf("memory: standing_lkg_refresh_skipped source=%s contribution=%s reason=generation_or_newer_publish", key.extension, key.contribution)
			}
			return
		}
		if standing == 0 {
			if ps.logf != nil {
				ps.logf("memory: standing_lkg_invalidated source=%s contribution=%s reason=confirmed_empty", key.extension, key.contribution)
			}
			return
		}
		if ps.logf != nil {
			ps.logf("memory: standing_lkg_refresh_stored source=%s contribution=%s duration_ms=%d entries=%d",
				key.extension, key.contribution, ps.tracker.clock().Sub(started).Milliseconds(), standing)
		}
	}()
}

// StandingInstallation reports whether the current process has a usable
// standing snapshot and asks for one detached preheat when it does not.
func (ps *Sources) StandingInstallation(p *extension.Extension) *StandingInstallation {
	out := &StandingInstallation{}
	if p == nil || ps == nil || ps.registry == nil {
		return out
	}
	id := p.Record.ID
	out.MemoryInstallation = Installation{InstalledAt: p.Record.InstalledAt, PermissionDigest: p.Record.GrantedDigest}
	if ps.tracker.fence(ps.purgeRevisionValue()) && ps.logf != nil {
		ps.logf("memory: standing_lkg_invalidated source=all reason=purge")
	}
	cur, epoch := ps.registry.SnapshotExactWithSettingsEpoch(id)
	if cur == nil || epoch&1 != 0 || !cur.Record.Enabled || cur.Problem != "" || ps.tracker.EngineConfig() != nil {
		ps.tracker.lkg.invalidateExtension(id)
		return out
	}
	keys := ps.activeStandingKeys(id)
	hp := ps.lookup(id)
	gen := ps.tracker.procGeneration(hp)
	if len(keys) == 0 || hp == nil || !memoryRuntimeEpoch(hp, epoch) || !ps.memorySourceCurrent(id, hp, epoch, gen) {
		ps.tracker.lkg.invalidateExtension(id)
		return out
	}
	ready, entries, age, refreshing := ps.tracker.lkg.readiness(keys, gen, epoch, ps.tracker.clock())
	out.StandingReady, out.StandingEntries, out.StandingAgeMS, out.StandingRefreshing = ready, entries, age.Milliseconds(), refreshing
	if !ready {
		ps.preheat(id)
		out.StandingRefreshing = ps.tracker.lkg.isRefreshing(keys)
	}
	return out
}

func (ps *Sources) activeStandingKeys(extensionID string) []memorySourceKey {
	var keys []memorySourceKey
	for _, src := range ps.registry.MemorySources() {
		if src.On && src.Extension == extensionID && src.Contribution != "" {
			keys = append(keys, memorySourceKey{extension: src.Extension, contribution: src.Contribution})
		}
	}
	return keys
}

func (ps *Sources) preheat(extensionID string) {
	if ps == nil || ps.registry == nil || ps.store == nil || ps.tracker.EngineConfig() != nil {
		return
	}
	for _, src := range ps.registry.MemorySources() {
		if !src.On || src.Extension != extensionID || src.Contribution == "" {
			continue
		}
		p, epoch := ps.registry.SnapshotExactWithSettingsEpoch(src.Extension)
		if p == nil || epoch&1 != 0 || !p.Record.Enabled || p.Problem != "" {
			continue
		}
		hp := ps.lookup(src.Extension)
		if !memoryRuntimeEpoch(hp, epoch) {
			continue
		}
		gen := ps.tracker.procGeneration(hp)
		target := memoryEngineTarget{source: src}
		result := memoryReadResult{hp: hp, epoch: epoch, generation: gen}
		ps.startStandingRefresh(DefaultMemoryReadBounds(), target, result, nil, ps.purgeRevisionValue())
	}
}

// readStandingLKG performs no provider I/O. Registry, runtime and purge epochs
// are checked before the snapshot is returned.
func (ps *Sources) readStandingLKG(target memoryEngineTarget, purgeEpoch assistantwire.PolicyEpoch, now time.Time) memoryReadResult {
	src := target.source
	out := memoryReadResult{
		read:    MemorySourceRead{Extension: src.Extension, Contribution: src.Contribution, Name: src.ExtensionName},
		lkgOnly: true,
	}
	p, epoch := ps.registry.SnapshotExactWithSettingsEpoch(src.Extension)
	if p == nil || epoch&1 != 0 || !p.Record.Enabled || p.Problem != "" ||
		p.Manifest == nil || !slices.Contains(p.Manifest.Items("memory_sources"), src.Contribution) {
		out.read.Err = ErrSourceChanged
		return out
	}
	hp := ps.lookup(src.Extension)
	gen := ps.tracker.procGeneration(hp)
	out.hp, out.epoch, out.generation = hp, epoch, gen
	if !memoryRuntimeEpoch(hp, epoch) || !ps.memorySourceCurrent(src.Extension, hp, epoch, gen) {
		out.read.Err = ErrSourceChanged
		return out
	}
	key := memorySourceKey{extension: src.Extension, contribution: src.Contribution}
	hit := ps.tracker.lkg.take(key, gen, epoch, purgeEpoch, now)
	if !hit.ok {
		out.read.Err = errMemoryLKGUnavailable
		out.lkgMiss = hit.reason
		return out
	}
	out.read.Pages, out.read.Drops = hit.pages, hit.drops
	out.lkgServed = true
	out.lkgReason = "cache_only"
	out.lkgAge = hit.age
	out.lkgEntries = hit.standing
	return out
}
