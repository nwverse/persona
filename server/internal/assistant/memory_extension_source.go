package assistant

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Memory-extension source (#13586): extmgr reads memory_sources, memoryapp validates and merges the pages, and the cache serves standing, dispatch, Inbox and recall assemblies.

// memorySourceReader is the extensions' manager as the memory source reads it.
type memorySourceReader interface {
	MemorySourceReads(ctx context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

var _ memorySourceReader = (*extmgr.Manager)(nil)

const (
	memoryExtensionFresh = memrecall.CacheFresh
	memoryExtensionRetry = memrecall.CacheRetryBase
	// memoryRecallMax is the most bytes of the memory extension's entries one recall returns, the most important first; memoryInboxMax the most the Inbox's helper is given, as much as an extension's Inbox context was.
	memoryRecallMax = 3072
	memoryInboxMax  = 1 << 10
)

// Bounds of reading one complete memory_sources contribution into the shared cache. Entry validation,
// applicability and ordering live in memoryapp; these are this manager's read limits for extmgr.
const (
	memoryExtensionPageLimit = 200
	memoryExtensionMaxPages  = 250
	// Time and byte limits fail the read rather than caching a prefix that hides later targeted-recall entries.
	memoryExtensionReadTimeout = 2 * time.Minute
	memoryExtensionTotalMost   = 128 << 20
	memoryExtensionCallTimeout = 10 * time.Second
	// Answer bytes; limit only caps entries, and the extension ends a page early to stay within it.
	memoryExtensionAnswerMost = 1 << 20
)

// memoryExtensionCache is the memoryExtensionSource of the extensions' manager, delegating stale-while-revalidate caching and bounded retry backoff (10s -> 20s -> 30s, 15m stale cap) to memrecall.BatchCache.
type memoryExtensionCache struct {
	r    memorySourceReader
	now  func() time.Time
	logf func(string, ...any)
	once sync.Once
	bc   *memrecall.BatchCache[memoryExtensionBatch]
}

const memoryExtensionWait = 3 * time.Second

var errMemorySourcesSlow = errors.New("the memory sources did not answer in time")

func (s *Service) setMemorySources(e any) {
	if r, ok := e.(memorySourceReader); ok {
		c := &memoryExtensionCache{r: r, logf: s.logf}
		s.memoryExtension = c
		if n, ok := e.(interface{ OnMemorySourcesChanged(func(context.Context)) }); ok {
			n.OnMemorySourcesChanged(func(ctx context.Context) { c.cache().NotifyChange(ctx) })
		}
	}
}
func (c *memoryExtensionCache) cache() *memrecall.BatchCache[memoryExtensionBatch] {
	c.once.Do(func() {
		c.bc = memrecall.NewBatchCache(
			func(ctx context.Context) (memoryExtensionBatch, bool) {
				generation := c.r.MemorySourcesGeneration()
				b, failed, dropped := memoryExtensionMergeReported(c.r.MemorySourceReads(ctx, memoryReadBounds()))
				if generation != c.r.MemorySourcesGeneration() {
					return memoryExtensionBatch{}, true
				}
				b.sourceGeneration = &generation
				if len(dropped) > 0 && c.logf != nil {
					c.logf("memory: ignored invalid applicability dimensions (entries kept): %s", memoryapp.FormatDrops(dropped))
				}
				return b, failed
			},
			c.r.MemorySourcesGeneration,
			func(b memoryExtensionBatch) bool { return len(b.Entries) > 0 },
			c.now,
		)
	})
	return c.bc
}

func (c *memoryExtensionCache) MemoryExtensionEntries(ctx context.Context, _ bool) (memoryExtensionBatch, error) {
	return c.cache().Get(ctx, memoryExtensionWait, errMemorySourcesSlow)
}

func (c *memoryExtensionCache) CachedMemoryExtensionEntries(ctx context.Context) memoryExtensionBatch {
	return c.cache().Cached(ctx)
}

func (c *memoryExtensionCache) MemorySceneConfigured() bool {
	reader, ok := c.r.(interface{ MemorySceneConfigured() bool })
	return ok && reader.MemorySceneConfigured()
}

// memoryReadBounds gives the extensions' manager this manager's limits for one memory_sources read.
func memoryReadBounds() extmgr.MemoryReadBounds {
	return extmgr.MemoryReadBounds{PageLimit: memoryExtensionPageLimit, MaxPages: memoryExtensionMaxPages,
		ReadTimeout: memoryExtensionReadTimeout, TotalMost: memoryExtensionTotalMost,
		CallTimeout: memoryExtensionCallTimeout, AnswerMost: memoryExtensionAnswerMost}
}

// memoryExtensionMerge merges sources' reads, dropping duplicate ids (the first wins). A failed source contributes no entries and marks failed; an untagged source's entries move to entryTrackUnknown.
func memoryExtensionMerge(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, bool) {
	b, failed, _ := memoryExtensionMergeReported(reads)
	return b, failed
}

func memoryExtensionMergeReported(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, bool, map[string]int) {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	merged := memoryapp.MergeSources(sources)
	return memoryExtensionBatch{Entries: merged.Entries(), Tagged: merged.Tagged(), Names: merged.Names(), StandingBytes: merged.Budget(), Drops: merged.Drops()}, merged.Failed(), merged.SemanticDrops()
}

func (b memoryExtensionBatch) standingOnly() memoryExtensionBatch {
	b.Entries = memoryapp.StandingOnly(b.Entries)
	return b
}

// assembleExtension assembles only b's extension entries under f; the ledger is assembled separately.
func (s *Service) assembleExtension(ctx context.Context, f assembleFor, b memoryExtensionBatch) assembled {
	return s.assembleMemorySources(ctx, f, nil, b, true, recallMode())
}

func (s *Service) extensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if s.memoryExtension == nil {
		return memoryExtensionBatch{}
	}
	return s.memoryExtensionEntries(ctx, true)
}

// queryExtensionBatch unions one bounded query-bearing semantic page with the standing pool; rules live in entrysources.
func (s *Service) queryExtensionBatch(ctx context.Context, sc memoryapp.Scene, b memoryExtensionBatch, personal bool) memoryExtensionBatch {
	c, ok := s.memoryExtension.(*memoryExtensionCache)
	if !personal || !ok || strings.TrimSpace(sc.Request(false).Query) == "" {
		return b
	}
	r, ok := c.r.(entrysources.QueryReader)
	if !ok {
		return b
	}
	p := entrysources.QueryRead(ctx, r, memoryReadBounds(), sc.Request(false), entrysources.QueryTimeout, entrysources.NewQueryResult(b.Entries, b.Tagged, b.Names, b.StandingBytes, b.Drops, b.sourceGeneration))
	b.Entries, b.Tagged, b.Names, b.StandingBytes, b.Drops, b.sourceGeneration = p.Entries(), p.Tagged(), p.Names(), p.StandingBytes(), p.Drops(), p.Generation()
	return b
}

type memoryExtensionCached interface {
	CachedMemoryExtensionEntries(ctx context.Context) memoryExtensionBatch
}

func (s *Service) cachedExtensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if c, ok := s.memoryExtension.(memoryExtensionCached); ok {
		return c.CachedMemoryExtensionEntries(ctx)
	}
	return s.extensionMemoryBatch(ctx)
}

// Scene reads are bounded separately from the asynchronous full pool refresh.
func (s *Service) sceneBatch(ctx context.Context, scene memoryapp.Scene, auto bool, pool memoryExtensionBatch) memoryExtensionBatch {
	c, ok := s.memoryExtension.(*memoryExtensionCache)
	if !ok {
		return pool
	}
	reader, ok := c.r.(interface {
		MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	})
	if !ok {
		return pool
	}
	ctx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	gen := c.r.MemorySourcesGeneration()
	if pool.sourceGeneration != nil && *pool.sourceGeneration != gen {
		pool = memoryExtensionBatch{}
	}
	configured := memoryapp.SceneConfigured(c)
	reads := reader.MemorySceneReads(ctx, memoryReadBounds(), scene.Request(auto))
	if gen != c.r.MemorySourcesGeneration() {
		return memoryExtensionBatch{}
	}
	if configured {
		pool = memoryExtensionBatch{}
	}
	if !slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool { return r.Err == nil && len(r.Pages) > 0 }) {
		return pool
	}
	b, _ := memoryExtensionMerge(reads)
	b.sourceGeneration = &gen
	// A cold cache has no trust decision yet.
	if pool.Entries == nil && pool.Names == nil && pool.Drops == nil && pool.StandingBytes == 0 {
		return b
	}
	b.Tagged = b.Tagged && pool.Tagged
	b.Entries = memoryapp.Combine(b.Entries, pool.Entries)
	b.StandingBytes = max(b.StandingBytes, pool.StandingBytes)
	b.Drops = memoryapp.MergeDrops(b.Drops, pool.Drops)
	b.Names = memoryapp.MergeIDs(b.Names, pool.Names)
	return b
}

func (s *Service) ownersPersonal(ctx context.Context, machine, session string) bool {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return false
	}
	_, guest, err := s.guestOf(ctx, machine, session)
	return err == nil && !guest
}
func (s *Service) canReadPersonalMemory(ctx context.Context, machine, session string) bool {
	return !isOutwardReader(ctx) && s.ownersPersonal(ctx, machine, session) && !s.outwardReader(ctx, machine, session)
}

func (s *Service) standingMemorySection(ctx context.Context, machine, session string) string {
	return s.standingMemorySectionWith(ctx, machine, session, nil)
}
func (s *Service) standingMemorySectionWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) string {
	if !s.canReadPersonalMemory(ctx, machine, session) {
		return ""
	}
	b := s.cachedExtensionMemoryBatch(ctx)
	version := s.live.standing.Open(machine, session, "")
	b.Entries = version.Select(b.Entries)
	if len(b.Entries) == 0 {
		return ""
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleStanding)
	f.renderStanding = true
	a := s.assembleExtension(ctx, f, b)
	section, entries := memoryapp.Standing(a.Entries, f.MemoryLang, b.standingBudget(s.memoryExtensionStandingBytes(ctx)))
	version.Remember(b.Entries, entries)
	s.journalMemory(ctx, session, "", "standing", entries)
	for _, e := range entries {
		dedup.Add(string(e.ID), normalizeMemoryLine(e.Text))
	}
	return section
}

func (s *Service) withStandingMemory(ctx context.Context, machine, session, snapshot string) string {
	return s.withStandingMemoryWith(ctx, machine, session, snapshot, nil)
}
func (s *Service) withStandingMemoryWith(ctx context.Context, machine, session, snapshot string, dedup *memrecall.TurnDedup) string {
	snapshot = appendSnapshotSection(snapshot, s.standingMemorySectionWith(ctx, machine, session, dedup))
	if seat, _ := s.activeSupervisor(ctx, session); seat.IsSpace() {
		snapshot = appendSnapshotSection(snapshot, s.rulebooks().LeaderSection(ctx, machine, session, dedup, s.ownersPersonal, normalizeMemoryLine))
	}
	return snapshot
}

func (s *Service) agentStartMemory(ctx context.Context, machine, query string) string {
	if machine == "" || machine != s.settings(ctx).MachineID || s.visitorTodo(ctx, "") != "" {
		return ""
	}
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return ""
	}
	f := assembleFor{Role: memoryapp.RoleHandOff, Query: query}
	s.checkMemoryApplicability(ctx, &f, "", "worker", "")
	f.handoffRules = memoryapp.HandoffRulesOn(s.memoryApplicabilityOn(ctx), s.memoryHandoffStandingOn(ctx))
	a := s.assembleExtension(ctx, f, b)
	if len(a.Entries) == 0 {
		return ""
	}
	s.journalMemory(ctx, "", "worker", "agent_start", a.Entries)
	return s.renderMemoryEntries(ctx, a)
}

func (s *Service) inboxMemoryContext(ctx context.Context, query string) []prompts.ExtensionContext {
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return nil
	}
	f := assembleFor{Role: memoryapp.RoleInbox, Query: query}
	s.checkMemoryApplicability(ctx, &f, "", "background", "")
	a := s.assembleExtension(ctx, f, b)
	entries := memoryapp.MostImportantWithin(a.Entries, memoryInboxMax)
	if len(entries) == 0 {
		return nil
	}
	s.journalMemory(ctx, "", "background", "inbox", entries)
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, "- "+oneLine(prompts.ContextBody(e.Text)))
	}
	return []prompts.ExtensionContext{{Name: oneLine(strings.Join(b.Names, ", ")), Text: strings.Join(lines, "\n")}}
}

type recalledMemory struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Extension string `json:"-"`
}

func (s *Service) resolveRecallProject(ctx context.Context, machine, session, explicitProject, tag string) (string, string) {
	isLeader := s.supervisionRoleOf(ctx, session).IsLeader()
	if isLeader || memrecall.NormalizeProject(explicitProject) != "" || memrecall.IsExplicitGlobalProject(explicitProject) {
		var boundSlug, boundName string
		if isLeader {
			boundSlug, boundName = s.leaderBoundProject(ctx, session)
		}
		return memrecall.ResolveProject(explicitProject, isLeader, boundSlug, boundName)
	}
	return memrecall.ResolveProjectWithContext("", false, "", "", s.nonLeaderProjectContext(ctx, machine, session, tag))
}
func (s *Service) nonLeaderProjectContext(ctx context.Context, machine, session, tag string) memrecall.ProjectContext {
	var bound, catalog []memrecall.KnownProject
	addKB := func(dst *[]memrecall.KnownProject, ps []*kb.Project) {
		for _, p := range ps {
			if p != nil && p.Live() && p.Status != "ignored" {
				*dst = append(*dst, memrecall.NewKnownProject(p.Slug, oneLine(p.Name), p.Aliases...))
			}
		}
	}
	canon := s.canonical(machine)
	if parent, side, _, _ := s.asideParent(ctx, canon, session); side && s.supervisionRoleOf(ctx, parent).IsLeader() {
		if slug, name := s.leaderBoundProject(ctx, parent); slug != "" || name != "" {
			bound = append(bound, memrecall.NewKnownProject(slug, name))
		}
	}
	query, cwd := s.live.turnRecall.TurnContext(session)
	e, _ := s.knowledge.Get(ctx)
	if blocks, end := compat.FindLeadingContextBlocks(query); len(blocks) > 0 {
		for _, blk := range blocks {
			if a := contextAttrs(blk.Attrs()); a["kind"] == "workspace" && e != nil && strings.TrimSpace(a["cwd"]) != "" {
				addKB(&bound, e.ProjectsForWork(s.canonical(strings.TrimSpace(a["machine"])), strings.TrimSpace(a["cwd"])))
			}
		}
		query = strings.TrimSpace(query[end:])
	} else if strings.HasPrefix(strings.TrimSpace(query), "<") && contextTagRe.MatchString(query) {
		query = ""
	}
	if e != nil {
		if cwd == "" {
			if ss, ok := s.nodeSession(canon, session); ok {
				cwd = sessionDir(ss)
			}
		}
		if cwd != "" {
			addKB(&bound, e.ProjectsForWork(canon, cwd))
		}
		if !s.isMain(ctx, session) {
			if t, ok := s.taskOf(ctx, canon, session); ok {
				addKB(&bound, s.projectsForTask(ctx, e, t, canon, ""))
			}
		}
		addKB(&catalog, e.Store.Projects())
	}
	return memrecall.NewProjectContext(bound, query, tag, catalog)
}

func (s *Service) recallExtensionMemory(ctx context.Context, session, tag, project string) []recalledMemory {
	return s.recallExtensionMemoryFor(ctx, session, memrecall.Automatic(tag), project, "")
}

func (s *Service) recallExtensionMemoryFor(ctx context.Context, session string, q memrecall.Query, projectSlug, projectName string) []recalledMemory {
	f := s.assembleForConversation(ctx, session, memoryapp.RoleRecall)
	if !f.Scene.NarrowRecall(q, projectSlug) {
		return nil
	}
	f.Scene = f.Scene.WithQuery(q.Tag())
	if slug := memrecall.NormalizeProject(projectSlug); slug != "" {
		f.MemoryPlace[memoryapp.PlaceProject] = slug
	}
	b := s.extensionMemoryBatch(ctx)
	if f.Scene.InSpace() || len(q.Layers()) > 0 || q.Domain() != "" || memoryapp.SceneConfigured(s.memoryExtension) {
		b = s.sceneBatch(ctx, f.Scene, false, b)
	}
	a := s.assembleExtension(ctx, f, b)
	if len(a.Entries) == 0 {
		return nil
	}
	candidates := memoryapp.RecallCandidates(b.Entries, a.Entries)
	picked := q.InSpace(f.Space, f.SpaceKnown, candidates).Select(
		memrecall.RecallSNREnabled(os.Getenv), candidates, projectSlug, projectName,
		&s.live.turnRecall, session, memoryRecallMax, normalizeMemoryLine,
	)
	var out []recalledMemory
	for _, p := range picked {
		out = append(out, recalledMemory{ID: p.ID(), Text: p.Text(), Extension: p.Extension()})
	}
	return out
}
