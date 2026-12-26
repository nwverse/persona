package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Memory sources (docs/extensions/extensions.md "Memory sources", #13532, #13586): a memory extension's
// memory_sources contribution answers memory.entries, read here for the assistant's memory assembler, which maps the
// pages (memoryExtensionBatchOf) and decides which entries reach which scene. Every call is bounded, every page's own
// fields are checked before any of it is used, and an extension whose read fails gives no entries this time: never its
// text instead. Once an extension declares the contribution (extension.DeclaresMemorySources), its text outlets are
// no longer delivered directly: its assistant instructions (extensionInstructions), its project and Inbox context
// (projectContext, inboxContext), its connectors' read tools in the assistant's conversations (memoryWithheld), its
// own MCP servers in the assistant (assistantMCPServers) and the skills in its data directory (extensionSkills).

// MemoryReadBounds bound a complete read of one memory_sources contribution.
type MemoryReadBounds struct {
	// PageLimit is the limit each call asks for. MaxPages (when > 0), ReadTimeout and TotalMost bound the complete read, never a prefix.
	PageLimit   int
	MaxPages    int
	ReadTimeout time.Duration
	TotalMost   int
	// CallTimeout bounds one call; AnswerMost is the most bytes one answer may hold.
	CallTimeout time.Duration
	AnswerMost  int
}

// DefaultMemoryReadBounds bounds the complete provider read before caching or assembly.
func DefaultMemoryReadBounds() MemoryReadBounds {
	return MemoryReadBounds{
		PageLimit: 200, MaxPages: 250, ReadTimeout: 2 * time.Minute,
		TotalMost: 128 << 20, CallTimeout: 10 * time.Second, AnswerMost: 1 << 20,
	}
}

// MemorySourceRead is what one memory_sources contribution answered: its pages in the order read, or why none (Err;
// the pages are then empty).
type MemorySourceRead struct {
	Extension, Contribution string
	// Dataset is set only for explicitly configured engines.
	Dataset string
	// Name is the extension's name, what the Inbox's background calls it.
	Name string
	// SceneMatched distinguishes a provider's query results from an unfiltered fallback.
	SceneMatched bool
	Pages        []wire.MemoryEntriesResult
	Err          error
	// Drops aggregates applicability dimensions that could not be decoded at
	// the JSON boundary, keyed "dimension/reason" by entry count. It contains no
	// entry id or text and is logged once per successful source read.
	Drops map[string]int
}

// The bounds of one page as memory.schema.json states them: a page's own fields beyond them fail the answer.
const (
	memoryPageEntriesMost  = 500
	memoryAfterMost        = 512
	memorySourceCacheFresh = time.Minute
)

// memoryChangedEvent is the optional JSON payload carried by a memory extension's
// "memory.changed" notification (extwire.EventMemoryChanged). All fields are optional so
// simple emitters can send an empty object while delta-aware extensions can scope
// invalidation to one contribution and deduplicate repeated or out-of-order updates via
// a monotonically increasing data_generation.
type memoryChangedEvent struct {
	Contribution   string `json:"contribution,omitempty"`
	DataGeneration uint64 `json:"data_generation,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type memorySourceKey struct {
	extension    string
	contribution string
}

type memorySourceState struct {
	runtime                       *hubExtension
	procGen                       uint64
	epoch                         uint64
	lifetime                      context.Context
	cancel                        context.CancelFunc
	lastGen                       uint64
	dirty                         bool
	cached                        MemorySourceRead
	cachedAt                      time.Time
	cachedOK                      bool
	nextRead, settled, cachedRead uint64
	failures                      int
	retryAt                       time.Time
	probing                       bool
	legacy                        bool
}

type memorySourcesTracker struct {
	mu              sync.Mutex
	entries         map[memorySourceKey]*memorySourceState
	engines         *memoryEngineConfig
	targetedPending bool
	now             func() time.Time
	caller          func(extension string) memoryCaller
	procGen         func(*hubExtension) uint64
	policyRevision  uint64

	// methodMu guards optional-method downgrades and confirmations, keyed by process generation.
	methodMu    sync.Mutex
	methodCache map[memoryMethodCacheKey]memoryMethodCacheState
}

func (t *memorySourcesTracker) fence(revision uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if revision > t.policyRevision {
		for _, st := range t.entries {
			st.cancel()
		}
		t.entries = nil
		t.policyRevision = revision
	}
}

func (t *memorySourcesTracker) procGeneration(hp *hubExtension) uint64 {
	if t.procGen != nil {
		return t.procGen(hp)
	}
	if hp == nil || hp.proc == nil {
		return 0
	}
	return hp.proc.Generation()
}

func (t *memorySourcesTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *memorySourcesTracker) dropExtension(ids ...string) {
	t.mu.Lock()
	t.targetedPending = false
	for key := range t.entries {
		if slices.Contains(ids, key.extension) {
			t.entries[key].cancel()
			delete(t.entries, key)
		}
	}
	t.mu.Unlock()
	// Take the method cache lock only after releasing the entry lock; the two caches never nest.
	t.dropMethods(ids...)
}

func (t *memorySourcesTracker) markChanged(hp *hubExtension, epoch, procGen uint64, keys []memorySourceKey, dataGen uint64, current func() bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !current() {
		return false
	}
	changed := false
	for _, key := range keys {
		st := t.sourceState(key, hp, procGen, epoch)
		if dataGen > 0 {
			if dataGen <= st.lastGen {
				continue
			}
			st.lastGen = dataGen
		}
		st.dirty = true
		st.cachedOK = false
		st.cancel()
		st.lifetime, st.cancel = context.WithCancel(context.Background())
		st.probing = false
		changed = true
	}
	if changed {
		t.targetedPending = true
	}
	return changed
}

func (t *memorySourcesTracker) takeTargeted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	targeted := t.targetedPending
	t.targetedPending = false
	return targeted
}

// sourceState is called with mu held. A new run or settings revision owns
// its own cache, notification sequence and circuit breaker.
func (t *memorySourcesTracker) sourceState(key memorySourceKey, hp *hubExtension, procGen, epoch uint64) *memorySourceState {
	st := t.entries[key]
	if st != nil && st.runtime == hp && st.procGen == procGen && st.epoch == epoch {
		return st
	}
	if st != nil {
		st.cancel()
	}
	lifetime, cancel := context.WithCancel(context.Background())
	st = &memorySourceState{runtime: hp, procGen: procGen, epoch: epoch, lifetime: lifetime, cancel: cancel}
	if t.entries == nil {
		t.entries = map[memorySourceKey]*memorySourceState{}
	}
	t.entries[key] = st
	return st
}

type memoryReadLease struct {
	state  *memorySourceState
	ctx    context.Context
	order  uint64
	legacy bool
	cached MemorySourceRead
	reuse  bool
}

func (t *memorySourcesTracker) beginRead(key memorySourceKey, hp *hubExtension, gen, epoch uint64, cfg *memoryEngineConfig, targeted, scene bool, current func() bool) (memoryReadLease, error) {
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.engines != cfg || !current() {
		return memoryReadLease{}, errMemorySourceChanged
	}
	st := t.sourceState(key, hp, gen, epoch)
	lease := memoryReadLease{state: st, ctx: st.lifetime, legacy: st.legacy}
	// A short scene request can borrow the last good pool across the
	// refresh boundary, but never past the hub's stale-data limit.
	fresh := memorySourceCacheFresh
	if scene {
		fresh = 15 * time.Minute
	}
	if targeted && !st.dirty && st.cachedOK && now.Sub(st.cachedAt) < fresh {
		lease.cached, lease.reuse = cloneMemorySourceRead(st.cached), true
	}
	if !st.retryAt.IsZero() {
		if now.Before(st.retryAt) || st.probing {
			return lease, errMemorySourceBackoff
		}
		if !scene && lease.reuse {
			return lease, nil
		}
		st.probing = true
	}
	st.nextRead++
	lease.order = st.nextRead
	return lease, nil
}

func (t *memorySourcesTracker) finishRead(lease memoryReadLease, read MemorySourceRead, scene, tried, legacy bool, parentErr error) {
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	st := lease.state
	if lease.ctx.Err() != nil || lease.order == 0 {
		return
	}
	if lease.order > st.settled {
		st.probing = false
		st.legacy = st.legacy || legacy
		if tried && !errors.Is(parentErr, context.Canceled) {
			st.settled = lease.order
			if read.Err == nil {
				st.failures, st.retryAt = 0, time.Time{}
			} else {
				st.failures++
				if st.failures >= memoryFailuresBeforeBackoff {
					delay := time.Second << min(st.failures-memoryFailuresBeforeBackoff, 6)
					st.retryAt = now.Add(min(delay, time.Minute))
				}
			}
		}
	}
	if !scene && tried && lease.order > st.cachedRead {
		st.cachedRead = lease.order
		st.cachedOK = read.Err == nil
		if st.cachedOK {
			st.dirty = false
			st.cached, st.cachedAt = cloneMemorySourceRead(read), now
		}
	}
}

func cloneMemorySourceRead(r MemorySourceRead) MemorySourceRead {
	r.Pages = slices.Clone(r.Pages)
	r.Drops = maps.Clone(r.Drops)
	return r
}

// memorySourceGeneration changes whenever an extension changes (installed, upgraded, removed, switched, set up), so
// the assistant's cache of what the memory sources answered is read again (memory_extension_source.go there).
var memorySourceGeneration atomic.Uint64

// memorySourcesChanged is told by changed: the memory sources are read again at the next assembly.
func memorySourcesChanged() { memorySourceGeneration.Add(1) }

// memorySourcesConfigChanged drops per-source cache entries for the changed extension and bumps the configuration generation.
func (ps *extensions) memorySourcesConfigChanged(c extension.Change) {
	if ps != nil {
		if c.Old != nil && c.Old.Record.ID != "" && c.Old.Record.ID != c.ID {
			ps.memory.dropExtension(c.ID, c.Old.Record.ID)
		} else {
			ps.memory.dropExtension(c.ID)
		}
	}
	memorySourcesChanged()
}

// MemorySourcesGeneration is the extensions' generation: a different one means a cached read may be out of date.
func (h *Manager) MemorySourcesGeneration() uint64 {
	if h.startedNow() && h.extensions != nil {
		ps := h.extensions
		ps.memory.fence(memorypurge.Revision())
		ps.memory.mu.Lock()
		for key, st := range ps.memory.entries {
			if !ps.memorySourceCurrent(key.extension, st.runtime, st.epoch, st.procGen) {
				st.cancel()
				delete(ps.memory.entries, key)
				memorySourcesChanged()
			}
		}
		ps.memory.mu.Unlock()
	}
	return memorySourceGeneration.Load() + memorypurge.Revision()
}

// OnMemorySourcesChanged registers a non-blocking callback invoked whenever a running memory extension reports a
// live data mutation via the "memory.changed" event so downstream caches can refresh immediately without waiting
// for the periodic polling interval.
func (h *Manager) OnMemorySourcesChanged(fn func(context.Context)) {
	if fn == nil {
		h.memorySourcesChangedCb.Store(nil)
		return
	}
	h.memorySourcesChangedCb.Store(&fn)
}

func (h *Manager) notifyMemorySourcesChanged(ctx context.Context) {
	if h == nil {
		return
	}
	if cb := h.memorySourcesChangedCb.Load(); cb != nil && *cb != nil {
		(*cb)(ctx)
	}
}

// memoryChanged handles a running extension's "memory.changed" notification (extwire.EventMemoryChanged): it verifies
// that the sender declares memory_sources, resolves the target contribution(s), deduplicates monotonic data_generation
// values per process instance, invalidates only the affected source(s), and notifies downstream caches to refresh.
func (ps *extensions) memoryChanged(hp *hubExtension, p *extension.Extension, params json.RawMessage) {
	if ps == nil || hp == nil || p == nil {
		return
	}
	id := p.Record.ID
	live, epoch := ps.reg.SnapshotExactWithSettingsEpoch(id)
	if live == nil || epoch&1 != 0 || ps.runtimeAt(id) != hp || !memoryRuntimeEpoch(hp, epoch) {
		return
	}
	if !extension.DeclaresMemorySources(p) {
		if hp.memChangedWarned.CompareAndSwap(false, true) {
			ps.logf("plugin %s: memory.changed ignored: extension does not declare memory_sources", id)
		}
		return
	}
	var ev memoryChangedEvent
	if trimmed := strings.TrimSpace(string(params)); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal(params, &ev); err != nil {
			if hp.memChangedWarned.CompareAndSwap(false, true) {
				ps.logf("plugin %s: memory.changed ignored: malformed params: %v", id, err)
			}
			return
		}
	}
	contrib := strings.TrimSpace(ev.Contribution)
	var keys []memorySourceKey
	for _, src := range ps.reg.MemorySources() {
		if !src.On || src.Extension != id {
			continue
		}
		if contrib != "" && src.Contribution != contrib {
			continue
		}
		keys = append(keys, memorySourceKey{extension: src.Extension, contribution: src.Contribution})
	}
	if len(keys) == 0 {
		if contrib != "" && hp.memChangedWarned.CompareAndSwap(false, true) {
			ps.logf("plugin %s: memory.changed ignored: unknown or disabled contribution %q", id, contrib)
		}
		return
	}
	gen := ps.memory.procGeneration(hp)
	if !ps.memory.markChanged(hp, epoch, gen, keys, ev.DataGeneration, func() bool {
		return ps.memorySourceCurrent(id, hp, epoch, gen)
	}) {
		return
	}
	if ps.h != nil {
		ps.h.notifyMemorySourcesChanged(ps.runtimeContext(nil))
	}
}

// errMemoryNotStarted is the one read before the extensions have started: nothing can be told yet, so the caller asks
// again soon rather than keeping "no memory sources".
var errMemoryNotStarted = errors.New("the extensions have not started")

var (
	errMemorySourceChanged = errors.New("the memory source changed during the read")
	errMemorySourceBackoff = errors.New("the memory source is backing off")
)

const memoryFailuresBeforeBackoff = 2

type memorySceneRead struct {
	wire.MemoryEntriesParams
	includeAssistantOnly bool
}

// MemorySourceReads reads the active unfiltered v1 pools, ordered by extension id. When
// triggered by a live memory.changed event, unchanged healthy sibling sources whose cached read is still within the
// periodic freshness window are reused so only the invalidated source(s) are re-read; periodic polling and config
// refreshes read every active source. A contribution whose program does not run, or whose read fails, says why and
// is logged; before startup there is one read, failed with errMemoryNotStarted.
func (h *Manager) MemorySourceReads(ctx context.Context, b MemoryReadBounds) []MemorySourceRead {
	return h.memoryReads(ctx, b, nil, false)
}

// MemorySceneReads asks for candidates. Only unfiltered reads can populate the shared cache.
// The assembler checks visibility for both paths and matches the unfiltered fallback locally.
func (h *Manager) MemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams) []MemorySourceRead {
	return h.memoryReads(ctx, b, &memorySceneRead{MemoryEntriesParams: scene}, false)
}

// PrimaryMemorySceneReads sends a query only to the selected primary engine.
func (h *Manager) PrimaryMemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []MemorySourceRead {
	return h.memoryReads(ctx, b, &memorySceneRead{MemoryEntriesParams: scene, includeAssistantOnly: includeAssistantOnly}, true)
}

func (h *Manager) memoryReads(ctx context.Context, b MemoryReadBounds, scene *memorySceneRead, primaryOnly bool) []MemorySourceRead {
	if !h.startedNow() {
		return []MemorySourceRead{{Err: errMemoryNotStarted}}
	}
	if h.extensions == nil {
		return nil
	}
	ps := h.extensions
	st := memorypurge.StoreOf(h.store)
	var ledger assistantwire.PurgeLedger
	if st != nil {
		var err error
		ledger, err = memorypurge.Load(ctx, st)
		if err != nil {
			return []MemorySourceRead{{Err: err}}
		}
	}
	h.MemorySourcesGeneration()
	purgeRevision := memorypurge.Revision()
	cfg, targets := ps.memoryEngineTargets(primaryOnly)
	if cfg != nil && scene == nil {
		// Only explicitly pinned supplemental legacy pools may feed standing and Inbox.
		// Never promote a primary or a scoped query response to a shared cache.
		targets = slices.DeleteFunc(targets, func(t memoryEngineTarget) bool {
			b := t.binding
			return b == nil || !b.AllowLegacyPool || !slices.Contains(b.Spaces, "") || cfg.Primary != nil && b.Extension == cfg.Primary.Extension && b.Contribution == cfg.Primary.Contribution
		})
	}
	targeted := scene != nil || ps.memory.takeTargeted()
	results := make([]memoryReadResult, len(targets))
	var work sync.WaitGroup
	for i, target := range targets {
		work.Go(func() {
			allowed, legacyAllowed := true, true
			if st != nil {
				allowed, legacyAllowed = ps.memoryPurgeReadPolicy(ledger, target)
			}
			if !allowed {
				results[i] = memoryReadResult{read: MemorySourceRead{
					Extension: target.source.Extension, Contribution: target.source.Contribution,
					Name: target.source.ExtensionName, Err: memorypurge.ErrRevoked,
				}}
				return
			}
			results[i] = ps.readMemorySource(ctx, b, scene, cfg, target, targeted, legacyAllowed)
		})
	}
	work.Wait()
	budget := 0
	if cfg != nil {
		budget = cfg.MaxBytes
	}
	out := make([]MemorySourceRead, 0, len(results))
	for i, result := range results {
		r := result.read
		if r.Err == nil && !ps.validMemoryRead(result) {
			r.Err = errMemorySourceChanged
		}
		if r.Err != nil {
			r.Pages, r.Drops = nil, nil
			if !errors.Is(r.Err, errMemorySourceBackoff) && !errors.Is(r.Err, errMemoryReadNotGranted) {
				if cfg == nil {
					ps.logf("plugin %s: memory.entries: none of its entries used this time: %v", r.Extension, r.Err)
				} else {
					ps.logf("plugin %s: memory.entries: configured source unavailable", r.Extension)
				}
			}
		} else if cfg != nil {
			space := ""
			if scene != nil {
				space = scene.Space
			}
			budget -= trimMemoryEngineRead(&r, space, min(budget, targets[i].binding.MaxBytes), !primaryOnly)
		}
		if len(r.Drops) > 0 {
			ps.logf("plugin %s: memory.entries: ignored undecodable applicability dimensions (entries kept): %s",
				r.Extension, memoryDropsSummary(r.Drops))
		}
		out = append(out, r)
	}
	if st != nil {
		err := memorypurge.Check(ctx, st, ledger.Epoch)
		if memorypurge.Revision() != purgeRevision || err != nil {
			// Never return pages after a failed fence. Preserve a scene deadline
			// separately so the caller can retain its independently fenced local pool.
			if scene != nil && !primaryOnly && ctx.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) && memorypurge.Revision() == purgeRevision && !slices.ContainsFunc(out, MemorySourceRead.Revoked) {
				return []MemorySourceRead{{Err: context.DeadlineExceeded}}
			}
			return []MemorySourceRead{{Err: memorypurge.ErrRevoked}}
		}
	}
	return out
}

func (ps *extensions) memoryPurgeReadPolicy(ledger assistantwire.PurgeLedger, target memoryEngineTarget) (allowed, legacyAllowed bool) {
	p := ps.reg.Snapshot(target.source.Extension)
	for _, candidate := range memoryPurgeTargets(p) {
		if candidate.Dataset == target.source.Contribution {
			legacyAllowed = !memorypurge.TargetBlocked(ledger, candidate)
			// Never downgrade a fenced writer to an unscoped pool.
			for _, writer := range ledger.Installations {
				if writer.Installation == candidate.Installation && memorypurge.TargetBlocked(ledger, writer) {
					legacyAllowed = false
				}
			}
			if target.binding == nil {
				return legacyAllowed, legacyAllowed
			}
			candidate.Dataset = target.binding.Dataset
			return !memorypurge.TargetBlocked(ledger, candidate), legacyAllowed
		}
	}
	return false, false
}

var errMemoryReadNotGranted = errors.New("memory read is outside the grant")

type memoryReadResult struct {
	read              MemorySourceRead
	hp                *hubExtension
	epoch, generation uint64
	lease             memoryReadLease
}

func memoryRuntimeEpoch(hp *hubExtension, epoch uint64) bool {
	return hp == nil || hp.settingsEpoch == nil || *hp.settingsEpoch == epoch
}

func (ps *extensions) memorySourceCurrent(id string, hp *hubExtension, epoch, gen uint64) bool {
	return !ps.reg.SettingsMoved(id, epoch) && ps.runtimeAt(id) == hp && ps.memory.procGeneration(hp) == gen
}

func (ps *extensions) validMemoryRead(r memoryReadResult) bool {
	return r.lease.ctx != nil && r.lease.ctx.Err() == nil && ps.memorySourceCurrent(r.read.Extension, r.hp, r.epoch, r.generation)
}

func (ps *extensions) readMemorySource(ctx context.Context, b MemoryReadBounds, scene *memorySceneRead, cfg *memoryEngineConfig, target memoryEngineTarget, targeted, legacyAllowed bool) (out memoryReadResult) {
	src, binding := target.source, target.binding
	r := &out.read
	*r = MemorySourceRead{Extension: src.Extension, Contribution: src.Contribution, Name: src.ExtensionName}
	p, epoch := ps.reg.SnapshotExactWithSettingsEpoch(src.Extension)
	if p == nil || epoch&1 != 0 || !p.Record.Enabled || p.Problem != "" ||
		p.Manifest == nil || !slices.Contains(p.Manifest.Items("memory_sources"), src.Contribution) {
		r.Err = errMemorySourceChanged
		return out
	}
	if binding != nil {
		r.Dataset = binding.Dataset
		if scene == nil && (!legacyAllowed || !binding.matches(p)) || scene != nil && !binding.allows(p, scene) {
			r.Err = errMemoryReadNotGranted
			return out
		}
		b.ReadTimeout = min(b.ReadTimeout, time.Duration(binding.TimeoutMS)*time.Millisecond)
	}
	callCtx, cancel := context.WithTimeout(ctx, b.ReadTimeout)
	defer cancel()
	out.hp, out.epoch = ps.runtimeAt(src.Extension), epoch
	if !memoryRuntimeEpoch(out.hp, epoch) {
		r.Err = errMemorySourceChanged
		return out
	}
	startCtx, stopStart := context.WithTimeout(callCtx, b.CallTimeout)
	caller, gen, capabilities, err := ps.memory.processCaller(out.hp, src.Extension, startCtx)
	stopStart()
	if err != nil {
		r.Err = err
		return out
	}
	out.generation = gen
	key := memorySourceKey{extension: src.Extension, contribution: src.Contribution}
	out.lease, r.Err = ps.memory.beginRead(key, out.hp, gen, epoch, cfg, targeted, scene != nil, func() bool {
		return ps.memorySourceCurrent(key.extension, out.hp, epoch, gen)
	})
	lease := out.lease
	if r.Err != nil || !ps.validMemoryRead(out) {
		if errors.Is(r.Err, errMemorySourceBackoff) && lease.reuse {
			*r = lease.cached
		} else if r.Err == nil {
			r.Err = errMemorySourceChanged
		}
		return out
	}
	readCtx, stop := memoryReadContext(callCtx, lease.ctx)
	defer stop()
	if process, ok := caller.(memoryProcessCaller); ok {
		var bound bool
		readCtx, stop, bound = process.proc.BindRun(readCtx)
		if !bound || process.proc.Generation() != gen {
			r.Err = errMemorySourceChanged
			return out
		}
		defer stop()
	}
	caller = fencedMemoryCaller{caller, func() bool { return ps.validMemoryRead(out) }}
	tried, legacy := false, false
	switch {
	case binding != nil && scene != nil:
		policy := *binding
		policy.AllowLegacyPool = policy.AllowLegacyPool && legacyAllowed
		tried, legacy = readMemoryEngine(readCtx, caller, capabilities, lease.legacy, b, policy, *scene, r)
	case scene != nil && out.hp != nil && ps.memory.readScene(readCtx, out.hp, gen, caller, b, scene.MemoryEntriesParams, r):
		tried = true
	case lease.reuse:
		*r = lease.cached
	default:
		tried = true
		r.Pages, r.Err = readMemoryPagesCollect(readCtx, caller, src.Contribution, b, &r.Drops)
	}
	if !ps.validMemoryRead(out) {
		r.Err = errMemorySourceChanged
		return out
	}
	ps.memory.finishRead(lease, *r, scene != nil, tried, legacy, ctx.Err())
	return out
}

// readScene returns false to restart at the beginning of the unfiltered pool.
// Capability belongs to a running extension, across all of its contributions.
func (t *memorySourcesTracker) readScene(ctx context.Context, hp *hubExtension, gen uint64, caller memoryCaller, b MemoryReadBounds, p wire.MemoryEntriesParams, r *MemorySourceRead) bool {
	if old := hp.legacyMemoryGeneration.Load(); old != nil && *old == gen {
		return false
	}
	p.Contribution = r.Contribution
	r.Pages, r.Err = readMemoryQuery(ctx, caller, &p, b, &r.Drops)
	if t.procGeneration(hp) != gen {
		r.Pages = nil
		r.Err = errors.New("memory source restarted")
		return true
	}
	if r.Err == nil {
		r.SceneMatched = strings.TrimSpace(p.Query) != ""
		return true
	}
	// An invalid cursor or a rejected value is not a capability signal.
	// Retry from the pool this turn, but probe again next turn.
	if p.After == "" && strings.Contains(strings.ToLower(r.Err.Error()), "unknown field") {
		hp.legacyMemoryGeneration.Store(&gen)
	}
	r.Err, r.Pages, r.Drops = nil, nil, nil
	return false
}

// memoryCaller is the program a contribution's calls go to (a *host.Proc; a test's).
type memoryCaller interface {
	Call(ctx context.Context, method string, params, out any) error
}

type fencedMemoryCaller struct {
	memoryCaller
	current func() bool
}

func (c fencedMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	if !c.current() {
		return errMemorySourceChanged
	}
	return c.memoryCaller.Call(ctx, method, params, out)
}

// readMemoryPages follows the contribution's existing opaque cursors until the source ends. A failed page, repeated
// cursor or exhausted resource budget fails the whole read: an incomplete prefix must never become the recall cache.
// readMemoryPages follows the contribution's cursors without collecting
// dimension diagnostics (tests and callers that do not log them).
func readMemoryPages(ctx context.Context, proc memoryCaller, contribution string, b MemoryReadBounds) ([]wire.MemoryEntriesResult, error) {
	return readMemoryPagesCollect(ctx, proc, contribution, b, nil)
}

// readMemoryPagesCollect is readMemoryPages plus aggregate JSON dimension
// counters when drops is non-nil.
func readMemoryPagesCollect(ctx context.Context, proc memoryCaller, contribution string, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, error) {
	return readMemoryQuery(ctx, proc, &wire.MemoryEntriesParams{Contribution: contribution}, b, drops)
}

func readMemoryQuery(ctx context.Context, proc memoryCaller, p *wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, error) {
	ctx, cancel := context.WithTimeout(ctx, b.ReadTimeout)
	defer cancel()
	var pages []wire.MemoryEntriesResult
	sent := map[string]bool{}
	after, total := "", 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("incomplete memory read: %w", err)
		}
		p.Limit, p.After = b.PageLimit, after
		page, size, err := memoryPage(ctx, proc, *p, b, drops)
		if err != nil {
			return nil, err
		}
		total += size
		if total > b.TotalMost {
			return nil, fmt.Errorf("incomplete memory read: answers over %d bytes", b.TotalMost)
		}
		pages = append(pages, page)
		if !page.HasMore || page.After == "" {
			return pages, nil
		}
		if b.MaxPages > 0 && len(pages) >= b.MaxPages {
			return nil, fmt.Errorf("incomplete memory read: over %d pages", b.MaxPages)
		}
		if sent[page.After] {
			return nil, errors.New("incomplete memory read: repeated cursor")
		}
		sent[page.After] = true
		after = page.After
	}
}

// memoryPage is one memory.entries call within b.CallTimeout, its answer checked (memoryPageOf).
func memoryPage(ctx context.Context, proc memoryCaller, params wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) (wire.MemoryEntriesResult, int, error) {
	cctx, cancel := context.WithTimeout(ctx, b.CallTimeout)
	defer cancel()
	raw, err := buswire.Call(cctx, proc, extwire.MemoryEntriesMethod, params)
	if err != nil {
		var re *rpc.Error
		switch {
		case ctx.Err() != nil:
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("canceled: %w", ctx.Err())
		case cctx.Err() != nil:
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("no answer in %s", b.CallTimeout)
		case errors.Is(err, errMemoryLegacyContract):
			return wire.MemoryEntriesResult{}, 0, errMemoryLegacyContract
		case errors.As(err, &re):
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("%s: %s", re.Code, repoWords(re.Message))
		}
		return wire.MemoryEntriesResult{}, 0, errors.New(repoWords(err.Error()))
	}
	v2, _ := proc.(memoryV2Caller)
	page, err := decodeMemoryPage(raw, b.AnswerMost, drops, params, v2.includeAssistantOnly)
	return page, len(raw), err
}

// memoryPageShape is a page's own fields, each told missing from wrong.
type memoryPageShape struct {
	Entries *[]json.RawMessage `json:"entries"`
	Tagged  *bool              `json:"tagged"`
	HasMore *bool              `json:"has_more"`
	After   *string            `json:"after"`
	// StandingBytes is the budget the program wants for its standing entries; the assistant caps it.
	StandingBytes *int64 `json:"standing_bytes"`
}

// memoryPageOf is raw as a page: refused whole when it is over most bytes or its own fields (entries as an array of at
// most 500, tagged, has_more, after of at most 512 characters, standing_bytes of at least 0) do not hold to the schema. An entry that is not an
// entry object is dropped alone; memoryExtensionBatchOf (the assistant's) checks the rest of each entry's rules.
func memoryPageOf(raw json.RawMessage, most int) (wire.MemoryEntriesResult, error) {
	return memoryPageOfCollect(raw, most, nil)
}

// memoryPageOfCollect is memoryPageOf plus aggregate counters for applicability
// blocks whose JSON shape cannot decode. The blocks are first taken as raw
// messages, so one wrong-typed dimension never fails the entry's outer decode.
func memoryPageOfCollect(raw json.RawMessage, most int, drops *map[string]int) (wire.MemoryEntriesResult, error) {
	return decodeMemoryPage(raw, most, drops, wire.MemoryEntriesParams{}, false)
}

func decodeMemoryPage(raw json.RawMessage, most int, drops *map[string]int, params wire.MemoryEntriesParams, owner bool) (wire.MemoryEntriesResult, error) {
	if len(raw) > most {
		return wire.MemoryEntriesResult{}, fmt.Errorf("an answer of %d bytes, over %d", len(raw), most)
	}
	var shape memoryPageShape
	if err := json.Unmarshal(raw, &shape); err != nil {
		return wire.MemoryEntriesResult{}, errors.New("an answer that is not a page")
	}
	switch {
	case shape.Entries == nil:
		return wire.MemoryEntriesResult{}, errors.New("a page without its entries")
	case shape.Tagged == nil || shape.HasMore == nil:
		return wire.MemoryEntriesResult{}, errors.New("a page without tagged or has_more")
	case len(*shape.Entries) > memoryPageEntriesMost:
		return wire.MemoryEntriesResult{}, fmt.Errorf("a page of %d entries, over %d", len(*shape.Entries), memoryPageEntriesMost)
	case shape.After != nil && utf8.RuneCountInString(*shape.After) > memoryAfterMost:
		return wire.MemoryEntriesResult{}, fmt.Errorf("a cursor over %d characters", memoryAfterMost)
	case shape.StandingBytes != nil && *shape.StandingBytes < 0:
		return wire.MemoryEntriesResult{}, errors.New("a negative standing_bytes")
	}
	page := wire.MemoryEntriesResult{Tagged: *shape.Tagged, HasMore: *shape.HasMore, Entries: make([]wire.MemoryEntry, 0, len(*shape.Entries))}
	if shape.After != nil {
		page.After = *shape.After
	}
	if shape.StandingBytes != nil {
		// Past any budget the assistant allows: kept at its cap there (memoryExtensionStandingMost), never wrapped.
		page.StandingBytes = int(min(*shape.StandingBytes, 1<<30))
	}
	for _, e := range *shape.Entries {
		var rawEntry memoryEntryJSON
		if json.Unmarshal(e, &rawEntry) != nil {
			continue
		}
		w := wire.MemoryEntry(rawEntry.memoryEntryWithoutTriple)
		if !rawEntry.allowed(params, owner) {
			continue
		}
		w.OriginSpace = mainSpace(w.OriginSpace)
		if rawEntry.Space != "" {
			w.OriginSpace = mainSpace(rawEntry.Space)
		}
		decodeMemoryDimension(rawEntry.Where, &w.Where, drops, "where")
		decodeMemoryDimension(rawEntry.Who, &w.Who, drops, "who")
		decodeMemoryDimension(rawEntry.When, &w.When, drops, "when")
		page.Entries = append(page.Entries, w)
	}
	return page, nil
}

// memoryEntryWithoutTriple is a fresh defined type so it carries no methods;
// the outer struct's raw where/who/when fields shadow the typed ones.
type memoryEntryWithoutTriple wire.MemoryEntry

type memoryEntryJSON struct {
	memoryEntryWithoutTriple
	Space      string          `json:"space"`
	Project    string          `json:"project"`
	Visibility string          `json:"visibility"`
	Where      json.RawMessage `json:"where"`
	Who        json.RawMessage `json:"who"`
	When       json.RawMessage `json:"when"`
}

// Check v2 labels before converting to the legacy wire entry. Older replies
// still pass through the source and applicability checks in Assistant.
func (e memoryEntryJSON) allowed(p wire.MemoryEntriesParams, owner bool) bool {
	owner = owner && mainSpace(p.Space) == ""
	if e.Space != "" && (mainSpace(e.Space) != mainSpace(p.Space) || e.OriginSpace != "" && mainSpace(e.Space) != mainSpace(e.OriginSpace)) {
		return false
	}
	if e.Project != "" && !(owner && len(p.Projects) == 0) && !slices.Contains(p.Projects, e.Project) {
		return false
	}
	if !owner && strings.HasPrefix(e.SourceRef, "project:") {
		// Historical project summaries were private. Never promote a legacy
		// response just because a project with that name is still active.
		if e.Project == "" || e.SourceRef != "project:"+e.Project || ext.NormalizeMemoryVisibility(e.Visibility) != ext.MemoryShared {
			return false
		}
	}
	if e.Visibility == "" {
		return true
	}
	switch ext.NormalizeMemoryVisibility(e.Visibility) {
	case ext.MemoryShared:
		return len(e.Categories) == 0
	case ext.MemoryPrivate:
		return owner
	}
	return false
}

// decodeMemoryDimension decodes one optional block on its own. A wrong JSON
// type nulls only that dimension and counts it; the rest of the entry survives.
func decodeMemoryDimension[T any](raw json.RawMessage, dst **T, drops *map[string]int, dimension string) {
	if len(raw) == 0 {
		return
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		*dst = nil
		memoryDimensionDrop(drops, dimension, "json_type")
	}
}

func memoryDimensionDrop(drops *map[string]int, dimension, reason string) {
	if drops == nil {
		return
	}
	if *drops == nil {
		*drops = map[string]int{}
	}
	(*drops)[dimension+"/"+reason]++
}

// memoryDropsSummary renders sorted "dimension/reason=count" pairs for one log
// line. It contains no entry ids or text.
func memoryDropsSummary(drops map[string]int) string {
	keys := make([]string, 0, len(drops))
	for key := range drops {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, drops[key]))
	}
	return strings.Join(parts, " ")
}

// memoryConnector says whether connector c is an extension's that declares memory_sources: the extension that runs it
// when one does (ownerOf), so a connector id another extension also names decides nothing; else (none runs it now)
// any extension that declares it and contributes c's id, the stricter reading.
func (ps *extensions) memoryConnector(c connector.Connector) bool {
	if ps == nil || ps.reg == nil || c == nil {
		return false
	}
	if hp := ps.ownerOf(c); hp != nil {
		return extension.DeclaresMemorySources(ps.reg.Get(hp.id))
	}
	return memoryConnectorIn(ps.reg.List(), c.ID())
}

// memoryConnectorIn says whether one of list that declares memory_sources contributes connector id (as installed, on
// or off).
func memoryConnectorIn(list []*extension.Extension, id string) bool {
	for _, p := range list {
		if !extension.DeclaresMemorySources(p) {
			continue
		}
		m := p.Full
		if m == nil {
			m = p.Manifest
		}
		if slices.ContainsFunc(m.Connectors(), func(c extension.ConnectorItem) bool { return c.ID == id }) {
			return true
		}
	}
	return false
}

// memoryWithheld says whether name is a read tool of a connector that an extension declaring memory_sources
// contributes: the assistant's conversations are not offered it, nor may they call it, as what it reads would reach
// them around the hub's filter (decisions_query recalls the entries instead). Its writes, and what coding Agents get
// of it (agent_tools), stay as they were.
func (h *Manager) memoryWithheld(name string) bool {
	if h.connectors == nil || h.extensions == nil || !h.connectors.ReadOnly(name) {
		return false
	}
	return h.extensions.memoryConnector(h.connectors.Owner(name))
}

// withoutMemoryReads is tools without the ones memoryWithheld withholds.
func (h *Manager) withoutMemoryReads(tools []proto.Tool) []proto.Tool {
	return slices.DeleteFunc(tools, func(t proto.Tool) bool { return h.memoryWithheld(t.Name) })
}

// memoryWithheldResult is the answer to a call of a withheld tool.
func memoryWithheldResult(name string) proto.ToolResult {
	return proto.TextResult(name+" is not offered in the assistant's conversations: Persona reads this extension's memory itself "+
		"and puts what each conversation may use in its context; decisions_query recalls more.", true)
}

// Revoked separates a lost grant from an unavailable optional scene read.
func (r MemorySourceRead) Revoked() bool {
	return errors.Is(r.Err, memorypurge.ErrRevoked) || errors.Is(r.Err, errMemoryReadNotGranted) || errors.Is(r.Err, errMemorySourceChanged)
}
