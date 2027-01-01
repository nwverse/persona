package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// canonicalCodexHome is home absolute, with its links resolved as far as it exists: a home that does not exist yet
// (Codex not used yet when the node starts) canonicalizes the same as it will once it does, so LegacyHome, fixed on
// the first configure, still equals that home in Homes later under a linked ancestor (macOS's /var, a linked /home).
func canonicalCodexHome(home, base string) string { return canonicalCodexHomeIn(home, base, nil) }

func canonicalCodexHomeIn(home, base string, pass *listFS) string {
	return codexhome.CanonicalHome(home, base, pass.realPath)
}

func (n *Node) externalCodex(id string) bool {
	if n.codexBlocked(id) {
		return true
	}
	if n.isAssistantSession(id) {
		return false
	}
	if a, live := n.agent(id); live && a.Agent == "codex" {
		return false
	}
	if _, ok := n.codexPool.Source(id); ok {
		return true
	}
	// An old opaque key must never fall through to Claude, even before inventory finishes loading.
	return strings.HasPrefix(id, "c0de-")
}

// registerRollouts registers the home index run's rollouts, with home resolved once for all of them.
func (n *Node) registerRollouts(home string, run *codexhome.ScanRun) {
	snap, ok := scanRolloutsSnapshot(home, nil, run)
	if !ok || snap == nil || len(snap.rollouts) == 0 {
		return
	}
	n.codexPool.RegisterRollouts(home, snap)
}

// What holds a rollout open, as the read-only reason names it.
const (
	codexHolderAppServer = "app-server"
	codexHolderCLI       = "Codex"
)

// codexHeldIdle: a rollout held open by a process node cannot join, untouched this long, is history (#2425). A bridge
// that keeps stdio app-servers for months holds the threads they once loaded: they showed "Unread" all along.
const codexHeldIdle = 24 * time.Hour

// codexHeldWorkingStale: a held rollout with an open turn that has seen no new write or activity this long stops
// reporting StatusWorking so runaway timers do not climb for hours when an external CLI waits on a prompt or stalls.
const codexHeldWorkingStale = 20 * time.Minute

// heldRecently: the rollout at path was written within codexHeldIdle (its last line's time or its mtime, the later).
func heldRecently(m quickMeta, path string, pass *listFS) bool {
	st, err := pass.stat(path)
	return err == nil && codexhome.HeldRecently(st.ModTime(), m.activity, time.Now(), codexHeldIdle)
}

// heldTurnStalled reports whether a held rollout's open turn has gone without new writes or activity for at least
// codexHeldWorkingStale.
func heldTurnStalled(m quickMeta, path string, pass *listFS) bool {
	var at time.Time
	if st, err := pass.stat(path); err == nil {
		at = st.ModTime()
	}
	return codexhome.TurnStalled(at, m.turnActivityAt, m.contentAt, time.Now(), codexHeldWorkingStale)
}

// rolloutRound is what one list rebuild looked up of the homes that keep threads as Codex does, and the ones it could
// not read. Codex and TRAE share it.
type rolloutRound struct {
	fs    *listFS
	index *codexhome.HomeIndex
	logf  func(string, ...any)
	// unavailableHomes is the home whose index or filesystem reads were unavailable, and why.
	unavailableHomes map[string]string
	// refreshingHomes are homes where a rollout lookup may have used a completed snapshot.
	refreshingHomes map[string]bool
	// rolloutSnapshots are completed rollouts pinned during a home index scan or cache contention.
	rolloutSnapshots map[string]*rolloutSnapshot
	// paginated is codexPaginatedThreads by home; each call globs and stats the home's App databases (#5970).
	paginated map[string]map[string]appdb.Thread
	// looks is the missLook by home that rolloutPathIn checks each thread with no rollout against.
	looks map[string]*missLook
	// titles pins the published title snapshot for each home used by this rebuild.
	titles map[string]*codexhistory.TitleSnapshot
}

// codexRound is what one list rebuild knows of Codex alone: its App, history and writer locks, the archives, and the
// rows it could not read.
type codexRound struct {
	rollouts *rolloutRound
	writers  *codexhome.WriterSnapshot
	// unavailable marks rows whose Codex filesystem was unavailable on this rebuild.
	unavailable map[string]bool
	// coverage tells which homes the list still covers.
	coverage *codexhome.ListCoverage
	// liveRows are healthy live Codex pane rows observed this rebuild, for stall fallback.
	liveRows     map[string]proto.Session
	desktop      map[string]bool   // Codex home → codexDesktopBusAvailable
	desktopQueue map[string]string // Codex home → queue CLI, including a missing route
	desktopRun   map[string]bool   // Codex home → desktop App process or bus running
	// apps is loadCodexAppState by Codex home: an ask per row globbed the home 1,100 times a second with 550 rows.
	apps map[string]*codexdesktop.Sidebar
	// checkedRolloutPaths records homes checked before following an already known rollout path.
	checkedRolloutPaths map[string]bool
	writerLockDirs      map[string]writerLockDirEntry
	historyTurns        map[string]map[string]string
	// writerLocks memoizes codexWriterLockHeldIn per (home, thread) so lock files are probed at most once.
	writerLocks map[codexWriterLockKey]bool
	// archivedDB caches archived-id maps per home, avoiding per-row global DB locks.
	archivedDB       map[string][2]map[string]bool
	questionArchives codexask.ArchiveCheck
	// codexBlocked memoizes codexBlockedIn(id, round) within one rebuild.
	codexBlocked map[string]bool
}

func (p *codexRound) rolloutFacts() *rolloutRound {
	if p == nil {
		return nil
	}
	return p.rollouts
}

func (p *rolloutRound) files() *listFS {
	if p == nil {
		return nil
	}
	return p.fs
}

// readHomesOf has the rebuild read homes through n's index, when n keeps one.
func (p *rolloutRound) readHomesOf(n *Node) {
	if p != nil && n.codexPool != nil {
		p.index = n.codexPool.Index()
		p.logf = n.logf
	}
}

// markRowUnavailable notes that row id is what the node last knew of it: its home could not be read in this rebuild.
func (p *codexRound) markRowUnavailable(id string) {
	if p == nil {
		return
	}
	p.unavailable[id] = true
}

func (p *codexRound) rowUnavailable(id string) bool { return p != nil && p.unavailable[id] }

// keepLiveRow keeps a pane's row for a later rebuild that cannot read its home.
func (p *codexRound) keepLiveRow(row proto.Session) {
	if p == nil || p.unavailable[row.SessionID] {
		return
	}
	// A pane's app-server overlay belongs to the current connection only.
	if caps := row.Capabilities; caps != nil && caps.QueueSendNow != nil && *caps.QueueSendNow {
		row.Queued = nil
	}
	p.liveRows[row.SessionID] = row
}

// missingHomes counts the homes whose threads the list lacks.
func (p *codexRound) missingHomes() int { return p.coverage.Missing(p.rollouts.unavailableHomes) }

// unsettled says something of Codex in the rebuild came from an earlier reading, or from none.
func (p *codexRound) unsettled() bool {
	return len(p.rollouts.refreshingHomes)+len(p.unavailable)+len(p.rollouts.unavailableHomes) > 0
}

type codexWriterLockKey struct {
	home   string
	thread string
}

type writerLockDirEntry struct {
	names map[string]bool
	ok    bool
}

func (p *codexRound) writerLockNames(home string) (map[string]bool, bool) {
	if p == nil || home == "" {
		return nil, false
	}
	if entry, seen := p.writerLockDirs[home]; seen {
		return entry.names, entry.ok
	}
	lockDir := filepath.Join(home, "thread-writer-locks")
	names, err := p.rolloutFacts().files().dirNames(lockDir)
	switch {
	case err == nil:
		set := make(map[string]bool, len(names))
		for _, name := range names {
			set[name] = true
		}
		p.writerLockDirs[home] = writerLockDirEntry{names: set, ok: true}
		return set, true
	case errors.Is(err, os.ErrNotExist):
		// A missing lock directory means no lock files exist in this pass.
		p.writerLockDirs[home] = writerLockDirEntry{ok: true}
		return nil, true
	default:
		// Permission or I/O error: fall back to direct os.Open probes (which fail closed as held).
		p.writerLockDirs[home] = writerLockDirEntry{ok: false}
		return nil, false
	}
}

func (p *codexRound) archivedInDB(home, thread string) bool {
	if home == "" || thread == "" {
		return false
	}
	if p == nil {
		return cachedCodexArchivedInDB(home, thread)
	}
	maps, seen := p.archivedDB[home]
	if !seen {
		maps = cachedCodexArchivedInDBMaps(home)
		if p.archivedDB == nil {
			p.archivedDB = make(map[string][2]map[string]bool)
		}
		p.archivedDB[home] = maps
	}
	return maps[0][thread] || maps[1][thread]
}

func (p *rolloutRound) markHomeUnavailable(home string, failure codexhome.HomeFailure) {
	if p == nil || home == "" || p.homeUnavailable(home) {
		return
	}
	p.unavailableHomes[home] = failure.Reason()
	logCodexHomeUnavailable(p.logf, p.index, home, failure)
}

func (p *rolloutRound) homeUnavailable(home string) bool {
	if p == nil || home == "" {
		return false
	}
	_, unavailable := p.unavailableHomes[home]
	return unavailable
}

func (p *rolloutRound) useRolloutRefresh(home string, refresh *rolloutRefresh) codexhome.HomeFailure {
	if p == nil || refresh == nil {
		return codexhome.NewHomeFailure(codexhome.ReasonCacheBusy)
	}
	previousRows := -1
	if refresh.previous != nil {
		previousRows = len(refresh.previous.rollouts)
	}
	if failure := p.index.RolloutSnapshotFailure(home, refresh.started, previousRows, refresh.indexRun); failure.Reason() != "" {
		return failure
	}
	p.markRefreshingRollouts(home, refresh.titles)
	return codexhome.HomeFailure{}
}

func (p *rolloutRound) pinRolloutSnapshot(home string, snapshot *rolloutSnapshot, titles *codexhistory.TitleSnapshot) {
	p.rolloutSnapshots[home] = snapshot
	p.markRefreshingRollouts(home, titles)
}

func (p *rolloutRound) markRefreshingRollouts(home string, titles *codexhistory.TitleSnapshot) {
	p.refreshingHomes[home] = true
	if _, ok := p.titles[home]; !ok {
		p.titles[home] = titles
	}
}

func (p *rolloutRound) refreshingRollouts(home string) bool {
	return p != nil && p.refreshingHomes[home]
}

// rolloutReadReady checks list readers that already have a rollout path and can skip the index lookup.
func (p *codexRound) rolloutReadReady(home string) bool {
	if p == nil {
		return true
	}
	if p.rolloutFacts().homeUnavailable(home) {
		return false
	}
	if p.checkedRolloutPaths[home] {
		return true
	}
	locked, snapshot := rolloutCacheFor(home).tryLockRolloutCache(home, p.rolloutFacts(), "rolloutReadReady")
	if locked != nil {
		locked.unlock()
	} else if snapshot == nil {
		return false
	}
	p.checkedRolloutPaths[home] = true
	return true
}

func (p *codexRound) desktopBusAvailable(home string) bool {
	if p == nil {
		return codexdesktop.CodexDesktopBusAvailable(home)
	}
	up, ok := p.desktop[home]
	if !ok {
		up = codexdesktop.CodexDesktopBusAvailable(home)
		p.desktop[home] = up
	}
	return up
}

func (p *codexRound) desktopQueueCLI(home string) string {
	if p == nil {
		return codexdesktop.CodexDesktopQueueCLI(home)
	}
	if cli, ok := p.desktopQueue[home]; ok {
		return cli
	}
	cli := codexdesktop.CodexDesktopQueueCLI(home)
	p.desktopQueue[home] = cli
	return cli
}

func (p *codexRound) desktopQueueAvailable(src codexdaemon.Source) bool {
	cli := p.desktopQueueCLI(src.Home())
	if runtime.GOOS == "windows" {
		// The pass already checked the profile and GUI once for this home.
		return cli != "" && rolloutUUID(src.Thread())
	}
	canonical := func(home, user string) string { return canonicalCodexHomeIn(home, user, p.rolloutFacts().files()) }
	return cli != "" && (codexdesktop.QueueCanOpen(cli, src.Home(), canonical) || codexdesktop.CodexQueueDesktopWriter(context.Background(), "", src.Desktop()))
}

func (p *codexRound) desktopAvailable(home string) bool {
	if p.desktopBusAvailable(home) {
		return true
	}
	return p.desktopQueueCLI(home) != ""
}

// desktopRunning reports whether the Codex App bus is live or discoverCodex saw a desktop App process for home.
func (p *codexRound) desktopRunning(n *Node, home string) bool {
	if p.desktopAvailable(home) {
		return true
	}
	if n == nil || n.codexPool == nil {
		return false
	}
	if p != nil {
		if run, ok := p.desktopRun[home]; ok {
			return run
		}
	}
	canon := canonicalCodexHomeIn(home, n.home, p.rolloutFacts().files())
	run := n.codexPool.DesktopRunning(canon)
	if p != nil {
		p.desktopRun[home] = run
	}
	return run
}

func (p *codexRound) historyLastTurns(home string) map[string]string {
	if p == nil {
		return codexHistoryLastTurnsIn(home, nil)
	}
	if p.rolloutFacts().homeUnavailable(home) {
		return nil
	}
	if p.historyTurns == nil {
		p.historyTurns = map[string]map[string]string{}
	}
	if m, ok := p.historyTurns[home]; ok {
		return m
	}
	var m map[string]string
	if p.rolloutFacts().refreshingRollouts(home) {
		m = codexHistoryLastTurnsCache.Cached(home)
	} else {
		m = codexHistoryLastTurnsIn(home, p.rolloutFacts().files())
	}
	p.historyTurns[home] = m
	return m
}

// appState is loadCodexAppState with each home's state looked up once per pass.
func (p *codexRound) appState(home string) *codexdesktop.Sidebar {
	if p == nil {
		return codexdesktop.LoadSidebar(home, codexDesktopProjectSnapshot)
	}
	if p.rolloutFacts().homeUnavailable(home) {
		return nil
	}
	app, ok := p.apps[home]
	if !ok {
		if p.rolloutFacts().refreshingRollouts(home) {
			app = codexdesktop.CachedSidebar(home)
		} else {
			app = codexdesktop.LoadSidebar(home, codexDesktopProjectSnapshot)
		}
		p.apps[home] = app
	}
	return app
}

func (p *rolloutRound) appThreads(home string) map[string]appdb.Thread {
	if p.refreshingRollouts(home) {
		return appdb.StateRows.Snapshot(home)
	}
	return codexAppThreads(home)
}

// missLook is newMissLookIn with each home's look taken once per pass, and again once it is a second old or a listing of
// every directory began after it (keepMiss keeps nothing for such a look): a long pass, the first after the node
// starts, still keeps the misses it finds.
func (p *rolloutRound) missLook(home string) *missLook {
	if p == nil {
		return newMissLookIn(home, nil, false)
	}
	if p.homeUnavailable(home) {
		return nil
	}
	look := p.looks[home]
	relisted := false
	if look != nil && time.Since(look.at) <= time.Second {
		var ok bool
		relisted, ok = relistedSinceIn(home, look.at, p)
		if !ok {
			return nil
		}
	}
	if look == nil || time.Since(look.at) > time.Second || relisted {
		look = newMissLookIn(home, p, look != nil)
		p.looks[home] = look
	}
	return look
}

// paginatedThreadOf is codexPaginatedThreadOf with each home's paginated threads looked up once per pass.
func (p *rolloutRound) paginatedThreadOf(src codexdaemon.Source) (appdb.Thread, bool) {
	if p == nil {
		return codexPaginatedThreadOf(src)
	}
	threads, ok := p.paginated[src.Home()]
	if !ok {
		if p.refreshingRollouts(src.Home()) {
			threads = cachedCodexPaginatedThreads(src.Home())
		} else {
			threads = codexPaginatedThreads(src.Home())
		}
		p.paginated[src.Home()] = threads
	}
	t, ok := threads[src.Thread()]
	return t, ok
}

func (n *Node) codexSessions(seen map[string]bool) []proto.Session {
	pass := newListRound()
	out := n.codexSessionsIn(seen, pass)
	n.linkCodexSidesIn(out, pass.rolloutFacts())
	return out
}

// codexSessionsIn lists the Codex threads as offline rows, looking up through pass (nil: each time).
func (n *Node) codexSessionsIn(seen map[string]bool, pass *listRound) []proto.Session {
	if n.codexPool == nil {
		return nil
	}
	if pass == nil {
		pass = newListRound()
	}
	cdx := pass.codex
	cdx.rolloutFacts().readHomesOf(n)
	seq := n.codexPool.BeginList()
	cfg := n.codexPool.Inventory()
	cdx.questionArchives = n.codexPool.Archives().Begin(time.Now(), n.pendingIxSessions.Load())
	deadline := time.Now().Add(n.CodexHomeListBudget())
	for _, home := range cfg.Homes {
		if n.codexPool.DirBlocked(home, pass.files().realPath) {
			continue
		}
		if ok, absent, failure := n.codexListHomeStatus(home, deadline, cdx.rolloutFacts()); !ok {
			cdx.rolloutFacts().markHomeUnavailable(home, failure)
		} else if !absent && cdx.questionArchives.Watching() && !cdx.rolloutFacts().refreshingRollouts(home) {
			cdx.questionArchives.Database(seen, func() map[string]time.Time {
				if a, ok := appdb.StateRows.Extra(home).(*codexdesktop.QuestionArchives); ok && a != nil {
					return a.Current(home == cfg.LegacyHome)
				}
				return nil
			}())
		}
	}
	previous, sources, writers, coverage, liveRollouts, liveEndpoints := n.codexPool.ListSnapshot(cfg)
	cdx.writers, cdx.coverage = &writers, coverage
	out := make([]proto.Session, 0, len(previous)+4)
	projects := map[string]string{}
	// Threads a runtime's session names (runtimecodex.go). own: those listed as their own row all the same, because
	// another program has them now. adopted: subagent rows whose parent or root thread a session names, by their
	// place in out: they hang off that session unless the thread's own row is listed.
	own := map[string]bool{}
	type adoption struct {
		row          int
		parent, root string
	}
	var adopted []adoption
	desktopAsks := map[string]codexdaemon.Source{}
	nativeQueues := map[string]map[string][]string{}
	nativeQueueIDs := map[string]map[string][]string{}
	nativeQueueInternal := map[string]map[string]int{}
	nativeQueueHasDB := map[string]bool{}
	nativeQueueRead := map[string]bool{}
	emitUnavailable := func(id string, src codexdaemon.Source) {
		last, ok := previous[id]
		if _, t, err := n.codexPool.Owner(id); err == nil {
			// A live app-server owns the thread, and what it says holds while the home cannot be read in this pass
			// (#26964): an archived thread does not come back from the last listing, and one with no rollout yet,
			// which needs nothing from disk, is listed from its owner (unavailableCodexRow) even with no last row.
			if t.Archived() {
				cdx.questionArchives.Confirm(id, t.ArchivedAt())
				return
			}
			if !ok && src.Path() == "" && !n.isAssistantSessionIn(id, pass) && !n.ownedAssistantSource(src.Thread()) {
				last, ok = proto.Session{SessionID: id, Agent: "codex", AgentName: filepath.Base(src.Home()), SourceThreadID: src.Thread()}, true
			}
		}
		if ok && !seen[id] && !pass.runtimeOf(src.Thread()).live &&
			(!n.listPolicy.Filtered(n.home, "codex", src.Path()) || n.listPolicy.KeepHas(id)) {
			seen[id] = true
			if last.Status == proto.StatusOffline && cdx.coverage.Carries(src.Home(), cdx.rollouts.unavailableHomes[src.Home()]) {
				out = append(out, last) // nothing runs in the home: its last row still holds
				return
			}
			cdx.coverage.Activate(src.Home())
			row := n.unavailableCodexRow(last)
			row.Title = codexhome.RowTitle(row.Title, row.Cwd) // empty only on a row from the owner alone
			out = append(out, row)
			cdx.markRowUnavailable(id)
		}
	}
	suppressed := map[string]bool{}
	type runtimePlanSource struct {
		id  string
		src codexdaemon.Source
	}
	runtimePlans := map[string]runtimePlanSource{}
	noteRuntimePlan := func(session, id string, src codexdaemon.Source) {
		if pass.runtimeRows[session] == nil {
			return
		}
		if _, duplicate := runtimePlans[session]; duplicate {
			id = ""
		}
		runtimePlans[session] = runtimePlanSource{id, src}
	}
	for id, src := range sources {
		if n.codexPool.DirBlocked(src.Home(), pass.files().realPath) {
			continue
		}
		if cdx.rolloutFacts().homeUnavailable(src.Home()) {
			emitUnavailable(id, src)
			continue // decorating it from the filesystem would wait on the same home
		}
		if seen[id] {
			suppressed[id] = true
			continue
		}
		// Guardian approval-review threads are never listed as agents (#5486, #8191).
		// codexThreadOriginIn always uses the App DB row when present, so skipping known DB guardians
		// before listedCodexSource/isAssistantSessionIn avoids per-row filesystem and assistant checks.
		claim := pass.runtimeOf(src.Thread())
		if !claim.live {
			if t, ok := codexAppThreadOfIn(src, cdx.rolloutFacts()); ok && codexdesktop.AppRowOrigin(t).Guardian() {
				continue
			}
		}
		observation := n.codexHook(id)
		src, visible := n.listedCodexSource(id, src, cdx)
		if cdx.rolloutFacts().homeUnavailable(src.Home()) {
			emitUnavailable(id, src)
			continue
		}
		observed := src.Path() == "" && observation.fresh() && observation.status != "" && !n.codexSourceArchived(id, src, cdx)
		if !visible && !observed || n.isAssistantSessionIn(id, pass) || n.ownedAssistantSource(src.Thread()) {
			continue
		}
		// A runtime's session is this thread: the conversation is listed once, as that session. While the session
		// runs, always; once it does not, unless another program has the thread (elsewhere, below).
		if claim.live {
			noteRuntimePlan(claim.session, id, src)
			suppressed[id] = true
			continue
		}
		elsewhere := false
		desktopViewOnly := false
		ownerAmbiguous := false
		if n.programRun(id, src, cdx) {
			continue
		}
		origin := codexThreadOriginIn(src, cdx)
		if origin.Guardian() { // an approval review of a tool call, not an Agent (#5486), its rollout gone too (#8191)
			continue
		}
		// A thread_spawn child of an assistant conversation works in its parent's Space directory. Allow that
		// verified child through the assistant-dir exclusion so the manager can fold it under the conversation and
		// count its work; unrelated assistant-directory threads stay hidden (#29846).
		allowAssistantChild := origin.Sub() && (n.assistantCodexParent(src.Home(), origin.Parent(), pass) ||
			origin.Root() != "" && origin.Root() != origin.Parent() && n.assistantCodexParent(src.Home(), origin.Root(), pass))
		if n.listPolicy.Filtered(n.home, "codex", src.Path()) && !n.listPolicy.KeepHas(id) { // another platform's runs (agentfilters.go)
			continue
		}
		s := proto.Session{SessionID: id, Agent: "codex", SourceKind: "codex_history", SourceThreadID: src.Thread(), Status: proto.StatusOffline,
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "仅查看：未发现可共享的 app-server 入口，请在电脑上打开会话"}
		var m quickMeta
		readPath := src.Path()
		if p := n.codexAppHistoryPath(src, cdx.rolloutFacts()); p != "" {
			readPath = p
		}
		if readPath != "" {
			var st os.FileInfo
			var err error
			if readPath == src.Path() && liveRollouts[id] == "" {
				st, err = pass.files().archiveStat(readPath)
			} else {
				st, err = pass.files().stat(readPath)
			}
			if err == nil {
				m = n.meta(readPath, st)
				if !n.codexAgentEligible(id, src.Path(), m.cwd, n.listPolicy.KeepSnapshot(), allowAssistantChild) {
					continue
				}
				s.Cwd, s.Model, s.LastText, s.UpdatedAt, s.Rev = m.cwd, m.model, snippet(m.lastText), lastUsed(m, st), st.Size()
				if m.codex && m.lastText != "" {
					s.Asks, s.AsksRead = m.asks, true
				}
				s.AgentSurface = m.surface
				s.Effort = m.effort
				m.turnErr.set(&s)
				setContext(&s, m)
				s.Goal, s.Plan = m.goal, m.plan
				title, ok := threadTitleIn(src.Home(), src.Thread(), cdx.rolloutFacts())
				if !ok {
					emitUnavailable(id, src)
					continue
				}
				s.Title = title
				untitled(&s, m)
			}
			if readPath != src.Path() && !s.UpdatedAt.IsZero() {
				// Persona's copy of an App chat's history is written when its transcript is read, never by the list: the
				// App's database says when the chat last changed, or a chat in use there reads quiet here (#25286).
				t, ok := cdx.rolloutFacts().paginatedThreadOf(src)
				if !ok {
					t, ok = codexAppThreadOfIn(withoutGoneRollout(src, pass.files()), cdx.rolloutFacts())
				}
				if ok && t.Updated().After(s.UpdatedAt) {
					s.UpdatedAt = t.Updated()
				}
			}
		} else if t, ok := codexAppThreadOfIn(src, cdx.rolloutFacts()); ok {
			// A Codex App chat whose rollout is gone: its row in the App's database (codex_appdb.go).
			if !n.codexAgentEligible(id, src.Path(), t.Cwd, n.listPolicy.KeepSnapshot(), allowAssistantChild) {
				continue
			}
			s.Cwd, s.Title, s.UpdatedAt, s.Rev = t.Cwd, t.Title, t.Updated(), t.UpdatedAtMs
		}
		s.AgentName = filepath.Base(src.Home())
		if holder := liveRollouts[id]; holder != "" && heldRecently(m, src.Path(), pass.files()) {
			// A stdio app-server (the Codex desktop App's own) has no way in, but the rollout it holds open says
			// whether a turn runs; unknown put a desktop task at work under the app's quiet spaces.
			// Bound open-turn Working by inactivity so a stalled or prompt-blocked external CLI does not climb forever.
			s.Status = proto.StatusUnknown
			stalled := false
			if m.turnOpen {
				if heldTurnStalled(m, src.Path(), pass.files()) {
					stalled = true
				} else {
					s.Status = proto.StatusWorking
				}
			} else if m.turnClosed {
				s.Status = proto.StatusDone // as a loaded idle thread on an app-server (codex_remote.go)
			}
			if ep := liveEndpoints[id]; ep != "" {
				s.ReadOnlyReason = n.codexPool.SharedReadOnlyReason(src.Home(), ep)
			} else if stalled {
				s.ReadOnlyReason = i18n.T(i18n.Default, "codex-history.stalled_turn", i18n.Args{"holder": holder})
			} else {
				s.ReadOnlyReason = holder + " 正在运行，但未提供共享入口；只能同步本地历史"
			}
		} else if m.turnOpen && !m.turnClosed && !m.turnActivityAt.IsZero() && time.Since(m.turnActivityAt) < codexFreshWorking && time.Since(m.turnActivityAt) >= -5*time.Minute {
			// liveRollouts refreshes every 30s; when a rollout is actively writing an open turn between scans or on
			// hosts where lsof misses it, keep StatusWorking instead of misreporting it as stopped (#12389).
			s.Status = proto.StatusWorking
		}
		observation.apply(&s, m)
		if c, t, err := n.codexPool.Owner(id); err == nil {
			t.Checklist().Apply(&s, m.codexPlanAt)
			elsewhere = true
			exitedIdle := n.codexPool.ExitedIdle(id, t)
			status := t.Status()
			if exitedIdle {
				status = proto.StatusOffline
			}
			s.SourceKind, s.SourceInstanceID, s.Status, s.Attached = "codex_app_server", c.Spec().ID, status, t.Joined()
			s.Capabilities.QueueEdit, s.Capabilities.QueueSendNow = codexdaemon.QueueControls(c, t)
			if !*s.Capabilities.QueueSendNow && c.Connected() && t.Parent() == "" && t.Turn() == "" && t.Ended() == "" && t.Status() != proto.StatusWorking && t.Status() != proto.StatusBlocked && n.codexDesktopQueuePausedIn(src, cdx) {
				s.Capabilities.QueueSendNow = proto.Bool(true)
			}
			if t.Failure() != "" { // turn/completed said it failed: before the rollout read has it
				reported(t.Failure(), t.FailureKind(), m.turnErr).set(&s)
			}
			if c.Spec().Name != "" {
				s.AgentName = c.Spec().Name
			}
			s.IsSubagent = t.Parent() != ""
			if rolloutUUID(t.Parent()) {
				s.ParentThreadID = t.Parent()
			} else {
				s.ParentThreadID = readCodexOriginIn(src.Path(), cdx).Parent()
			}
			if t.Title() != "" {
				s.Title = t.Title()
			}
			if t.Cwd() != "" {
				s.Cwd = t.Cwd()
			}
			if t.Model() != "" {
				s.Model = t.Model()
			}
			if cOwner, tOwner, driven := n.codexPool.EffortThread(id); driven {
				s.Model = n.codexPool.ModelNow(id, cOwner, tOwner, s.Model)
				s.Capabilities.Model = proto.Bool(true)
			}
			s.Capabilities.Send, s.Capabilities.Attach = t.Parent() == "", t.Parent() == ""
			s.Capabilities.Approve, s.Capabilities.Interrupt = t.Joined(), t.Turn() != "" && t.Parent() == ""
			if (t.Status() == proto.StatusWorking || t.Status() == proto.StatusBlocked) && t.ExternalTurn() {
				s.SetExternalTurn(true)
			}
			s.ReadOnlyReason = ""
			if t.Parent() != "" {
				s.ReadOnlyReason = "仅查看：这个子 Agent 由父 Agent 驱动"
			}
			if src.Path() == "" {
				s.ReadOnlyReason = "此会话尚未生成本地历史，实时接入后可查看新输出"
			}
			n.codexEffortRow(id, &s.Efforts, &s.Effort, m) // codex_effort.go
			n.codexPool.SpeedRow(&s)
			n.codexRewindRow(id, &s)
			if !exitedIdle && s.Suggestion == "" && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) && t.Failure() == "" && !t.Interrupted() && t.Parent() == "" {
				s.Suggestion = n.listPolicy.Suggestions().Text(id)
				if s.Suggestion == "" && n.listPolicy.Suggestions().Pending(id) {
					s.SetNativeSuggestionPending(true)
				}
			}
		} else if err != codexdaemon.ErrNoOwner {
			ownerAmbiguous = true
			if err == codexdaemon.ErrMultipleOwners {
				if summary, ok := n.codexPool.LoadedSummary(id); ok {
					if summary.Status() != "" && summary.Status() != proto.StatusOffline {
						s.Status = summary.Status()
					}
					if summary.Title() != "" {
						s.Title = summary.Title()
					}
					if summary.Cwd() != "" {
						s.Cwd = summary.Cwd()
					}
					if summary.Model() != "" {
						s.Model = summary.Model()
					}
					s.IsSubagent = summary.Parent() != ""
					if rolloutUUID(summary.Parent()) && s.ParentThreadID == "" {
						s.ParentThreadID = summary.Parent()
					}
					if (summary.Status() == proto.StatusWorking || summary.Status() == proto.StatusBlocked) && summary.ExternalTurn() {
						s.SetExternalTurn(true)
					}
				}
			}
			s.ReadOnlyReason = err.Error()
		} else if cdx.Chat(src) {
			// Retain App identity and grouping when an update removes its bus, including database-only chats.
			s.AgentName, s.AgentSurface = "Codex App", transcript.SurfaceDesktop
			s.Capabilities.QueueEdit, s.Capabilities.QueueSendNow = proto.Bool(false), proto.Bool(false)
			busUp := cdx.desktopBusAvailable(src.Home())
			queueUp := !busUp && cdx.desktopQueueAvailable(src)
			paused := queueUp && n.codexDesktopQueuePausedIn(src, cdx)
			s.Capabilities.Send = busUp || (queueUp && !paused)
			elsewhere, desktopViewOnly = s.Capabilities.Send, !s.Capabilities.Send
			if paused {
				s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopQueuePausedKey)
			} else {
				s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopUnavailableKey)
			}
			cdx.appState(src.Home()).Place(&s, src.Desktop(), src.Thread(), false, func() bool { return n.codexSourceArchived(s.SessionID, src, cdx) })
			if !busUp {
				// Interrupting a running turn requires the legacy follower bus; native queue delivery only enqueues messages.
				s.Capabilities.Interrupt = false
			}
			if s.Capabilities.Send {
				s.Capabilities.AnswerQuestions = true
				s.ReadOnlyReason = ""
				if busUp {
					n.codexApp.Decorate(&s, src.Home(), m.desktopObservation(src, cdx))
				} else if s.Model == "" {
					if app := cdx.rolloutFacts().appThreads(src.Home())[src.Thread()]; app.Model != "" {
						s.Model = app.Model
						if s.Effort == "" {
							s.Effort = app.Effort
						}
					}
				}

			}
		} else if origin.Desktop() { // a subagent whose rollout is gone too: its database row (#8191)
			if origin.Parent() != "" {
				s.AgentName, s.ParentThreadID, s.AgentSurface = "Codex App", origin.Parent(), transcript.SurfaceDesktop
				s.ReadOnlyReason = "仅查看：这个子 Agent 由父 Agent 驱动"
				cdx.appState(src.Home()).Place(&s, src.Desktop(), origin.Parent(), true, func() bool { return n.codexSourceArchived(s.SessionID, src, cdx) })
			}
		} else if origin.CLI() {
			s.AgentName, s.AgentSurface = "Codex CLI", transcript.SurfaceCLI
		} else if transcript.CodexSurface(origin.Originator()) == transcript.SurfaceT3Code {
			s.AgentName, s.AgentSurface = "T3 Code", transcript.SurfaceT3Code
		}
		if !nativeQueueRead[src.Home()] {
			if !cdx.rolloutFacts().refreshingRollouts(src.Home()) {
				if texts, cids, internal, hasDB, err := codexNativeQueueItemsIn(src.Home(), pass.files()); err == nil {
					nativeQueues[src.Home()] = texts
					nativeQueueIDs[src.Home()] = cids
					nativeQueueInternal[src.Home()] = internal
					nativeQueueHasDB[src.Home()] = hasDB
				}
			}
			nativeQueueRead[src.Home()] = true
		}
		if queues := nativeQueues[src.Home()]; queues != nil {
			s.SetQueue(queues[src.Thread()], nativeQueueInternal[src.Home()][src.Thread()])
			if nativeQueueHasDB[src.Home()] {
				n.Observe(id, src.Home(), src.Thread(), nativeQueueIDs[src.Home()][src.Thread()], codexqueue.SourceSQLite, true)
			}
		} else if last, ok := previous[id]; ok {
			// A transient database failure is not evidence that Codex consumed input.
			s.SetQueue(last.Queued, last.QueuedInternal())
		}
		if withdrawn := n.withdrawnQueuedIDs(id); len(withdrawn) > 0 {
			s.SetWithdrawnQueuedIDs(withdrawn)
		}
		if claim.session != "" {
			if !elsewhere {
				noteRuntimePlan(claim.session, id, src)
				suppressed[id] = true
				continue // nothing else has the thread: the runtime's session, though not running, is the conversation
			}
			own[src.Thread()] = true
		}
		n.decorateCodexSessionIn(&s, src, cfg.LegacyHome, projects, cdx)
		if s.IsSubagent && len(pass.runtimes) > 0 {
			if root := origin.Root(); pass.runtimeOf(s.ParentThreadID).session != "" || pass.runtimeOf(root).session != "" {
				adopted = append(adopted, adoption{len(out), s.ParentThreadID, root})
			}
		}
		if s.SourceKind == "codex_history" && !s.Capabilities.Send && !s.IsSubagent && !n.codexBlockedIn(id, cdx) && !ownerAmbiguous {
			// A shared stamp corroborated by the App sidebar uses the same takeover safeguards.
			if origin.OfApp() || desktopViewOnly && origin.SharedStamp() && cdx.appState(src.Home()).Listed(src.Thread()) {
				liveWriter := liveRollouts[id] != "" || s.Status == proto.StatusWorking || n.codexPool.Connecting(src.Home())
				if !liveWriter && !cdx.desktopAvailable(src.Home()) {
					resumable := n.codexResumableIn(context.Background(), id, pass)
					if resumable {
						s.Capabilities.Terminal = true
						s.Capabilities.StopCause = n.codexHistoryStopCause(id, src, m, true)
					}
					if takeover := n.codexTakeoverRowIn(id, src, m, false, cdx); takeover != nil {
						s.Capabilities.Takeover = takeover
						if takeover.CanResume || resumable {
							s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopRecoverableKey)
						} else {
							s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopContinueOnlyKey)
						}
					} else if resumable {
						s.ReadOnlyReason = i18n.T(i18n.Default, codexDesktopRecoverableKey)
					}
				}
			} else if !desktopViewOnly {
				if s.Status == proto.StatusOffline && n.codexResumableIn(context.Background(), id, pass) {
					// Nothing has it open: a stopped agent, read-only like any (stopped.go, #4754); its terminal page's Resume
					// brings it back in a new tab (session.start, codex_resume.go).
					s.Capabilities.Terminal = true
					s.ReadOnlyReason = stoppedReason
					s.Capabilities.StopCause = n.stopCause(id)
				}
				if !cdx.rolloutFacts().homeUnavailable(src.Home()) {
					s.Capabilities.Takeover = n.codexTakeoverRowIn(id, src, m, liveRollouts[id] != "" || s.Status == proto.StatusWorking, cdx)
				}
			}
		}
		if cdx.rolloutFacts().homeUnavailable(src.Home()) {
			emitUnavailable(id, src)
			continue
		}
		if n.codexBlockedIn(id, cdx) {
			markCodexConflict(&s)
		}
		s.Title = codexhome.RowTitle(s.Title, s.Cwd)
		// The rollout belongs to the thread across writer transitions. Approval
		// authority still belongs to the joined runtime and is independent.
		exitedOffline := n.codexPool != nil && n.codexPool.Exits().IsExited(id) && s.Status == proto.StatusOffline
		if !ownerAmbiguous && !exitedOffline && !s.IsSubagent && s.ParentThreadID == "" && s.SourceKind != "identity_conflict" &&
			time.Since(s.UpdatedAt) < codexask.AskMaxAge && (s.SourceKind == "codex_app_server" && s.Capabilities.Send || cdx.Chat(src)) {
			desktopAsks[id] = src
			s.Capabilities.AnswerQuestions = s.Capabilities.Send
		}
		seen[id] = true
		out = append(out, s)
	}
	for session, source := range runtimePlans {
		if source.id != "" {
			n.runtimeCodexChecklist(pass.runtimeRows[session], source.id, source.src, cdx.rolloutFacts())
		}
	}
	// A subagent of a thread a runtime's session is (codex_thread): that session is its parent and its root, in place
	// of the thread's own row, which is not listed.
	for _, a := range adopted {
		if c := pass.runtimeOf(a.parent); c.session != "" && !own[a.parent] {
			out[a.row].ParentSessionID = c.session
		}
		if c := pass.runtimeOf(a.root); c.session != "" && !own[a.root] {
			out[a.row].RootSessionID = c.session
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	codexhierarchy.ResolveSessions(out)
	codexdesktop.SlotSessions(out)
	codexhierarchy.ClearSpacesFor(out, n.codexPool.Exits().IsExited)
	saved := make(map[string]proto.Session, len(out)+len(suppressed))
	for id, last := range previous {
		if cdx.rolloutFacts().homeUnavailable(sources[id].Home()) || cdx.rowUnavailable(id) || suppressed[id] {
			saved[id] = last // keep observed metadata across stalls and live/runtime ownership
		}
	}
	for id, row := range cdx.liveRows {
		if !cdx.rowUnavailable(id) && !cdx.rolloutFacts().homeUnavailable(sources[id].Home()) {
			if src, known := sources[id]; known {
				saved[id] = codexhome.LiveRow(row, previous[id], src.Thread())
			}
		}
	}
	for i := range out {
		id := out[i].SessionID
		if _, candidate := desktopAsks[id]; candidate && (out[i].IsSubagent || out[i].ParentThreadID != "" ||
			!n.nativeQuestionVisible(out[i], func() ownPersona { return pass.ownPersona(n) })) {
			delete(desktopAsks, id)
			if out[i].Capabilities != nil {
				out[i].Capabilities.AnswerQuestions = false
			}
		}
		if !cdx.rowUnavailable(id) {
			saved[id] = out[i]
		}
		// Keep only native observations in lastRows. Read the current owner's
		// projection even on passes which could not access the home.
		if out[i].SourceKind == "codex_app_server" {
			if owner, t, err := n.codexPool.Owner(id); err == nil && owner.Spec().ID == out[i].SourceInstanceID {
				owner.ProjectQueue(&out[i], t)
			}
		}
	}
	n.codexPool.PublishList(seq, cdx.coverage, cdx.questionArchives, cdx.unavailable, cdx.rolloutFacts().unavailableHomes, cdx.rolloutFacts().refreshingHomes, saved, desktopAsks)
	return out
}
