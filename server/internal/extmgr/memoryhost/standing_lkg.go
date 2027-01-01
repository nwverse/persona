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
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// standingLKGMaxAge bounds how long a healthy standing read may cover provider
// failures. Age is measured from that successful read, not refreshed by use.
const standingLKGMaxAge = 15 * time.Minute

var errMemoryLKGUnavailable = errors.New("no valid standing memory snapshot")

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
	mu      sync.Mutex
	sources map[memorySourceKey]*standingLKGSource
}

type standingLKGSource struct {
	changeGen     uint64
	newestOrder   uint64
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
	if src.procGen != procGen || src.settingsEpoch != settingsEpoch {
		src.procGen, src.settingsEpoch = procGen, settingsEpoch
		src.newestOrder = 0
		src.snapshot = nil
	}
	if order > src.newestOrder {
		src.newestOrder = order
	}
	return src.changeGen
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
	if standing == 0 {
		cleared = src.snapshot != nil
		src.snapshot = nil
		return standing, cleared
	}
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
		return invalidate("ttl")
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
	if src == nil || src.snapshot == nil {
		return 0
	}
	src.snapshot = nil
	src.changeGen++
	return 1
}

func (c *standingLKGCache) invalidateAll() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	cleared := 0
	for _, src := range c.sources {
		src.changeGen++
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
