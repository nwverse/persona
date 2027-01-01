package codexterminal

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// Herdr names the raw thread. A running process identifies its home; without one
// use a unique indexed rollout, or verify a legacy rollout before claiming it.
func (n Identity) codexPaneOwner(a host.Agent, reported, bound string) (home string, verified bool) {
	r := n.Pool
	if r == nil {
		return n.Home, true
	}
	if kind := host.ParsePane(a.PaneID).Kind; kind != host.Herdr && kind != host.HerdrCore {
		if reported == "" && bound != "" {
			if s, ok := n.Pool.Source(bound); ok && s.Home() != "" {
				return s.Home(), true
			}
		}
		return n.PaneHome(a.PaneID), true
	}
	_, _, named := codexrewrite.TitleName(a.Title)
	return r.HerdrOwner(a.PaneID, reported, bound, named, n.Home)
}

type codexPaneQuery struct {
	home, reported, bound, title, taken string
	waiting, verified, moved            bool

	hook string
}

type paneMatch struct {
	ID, Named, Titled string
}

type PaneMatch = paneMatch

type codexPaneRead struct {
	query   codexPaneQuery
	started time.Time
	done    chan struct{}
	result  PaneMatch
}

// codexPaneReadRetry is the cooldown before an unfinished pane lookup may be superseded by a fresh bounded read,
// so a wedged syscall or stale query does not leave a recovered pane unlisted indefinitely.
const codexPaneReadRetry = 5 * time.Second

// codexPaneMaxInflight bounds concurrent unfinished lookups for a single pane so one permanently wedged mount
// cannot exhaust codexPaneReadSlots for healthy panes.
const codexPaneMaxInflight = 2

type paneReads struct {
	sync.Mutex
	pending  map[string]*codexPaneRead
	inflight map[string]int
	retry    time.Duration // zero uses codexPaneReadRetry
}

type PaneReads = paneReads

// Reserve work for live panes even when every history-index worker is already in a slow filesystem.
var codexPaneReadSlots = make(chan struct{}, 8)

// A timed-out observation is consumed by the next refresh, or retired when
// the pane disappears. An unfinished syscall continues to count against the global limit.
func (p *PaneReads) Retain(panes []host.Agent) {
	p.Lock()
	defer p.Unlock()
	for id, read := range p.pending {
		if !slices.ContainsFunc(panes, func(a host.Agent) bool { return a.PaneID == id }) {
			select {
			case <-read.done:
				delete(p.pending, id)
			default:
				if time.Since(read.started) >= cmp.Or(p.retry, codexPaneReadRetry) {
					delete(p.pending, id)
				}
			}
		}
	}
}

// Even an old/archived thread can be the current pane. Its history and title lookups
// can block in the filesystem. Share one outstanding lookup per pane, limit workers
// across nodes, supersede an expired pending read after a bounded cooldown, and never
// reuse another pane identity's result after a timeout.

func (n Identity) PaneIdentity(a host.Agent, bound string, waiting bool, taken map[string]host.Agent, deadline time.Time, ignoreHookID string) (PaneMatch, bool) {
	hook, reported := n.Hooks.Pane(a), a.SessionID()
	if ignoreHookID != "" && hook == ignoreHookID {
		hook = ""
	}
	if reported == "" && hook != "" {
		bound = hook
	} else if n.Pool != nil && bound != "" && n.Source.OtherProduct(bound) {
		bound = "" // a switch from another engine started this Codex in that session's pane (#34362): not its thread
	}
	q := codexPaneQuery{reported: reported, bound: bound, title: a.Title, waiting: waiting, hook: hook}
	q.home, q.verified = n.codexPaneOwner(a, q.reported, bound)
	if q.home == "" {
		return PaneMatch{}, false
	}
	if q.reported == "" && bound != "" {
		if n.State != nil {
			if st, ok := n.State.Get(bound); ok {
				q.moved = st.Pane() != "" && st.Pane() != a.PaneID
			}
		}
		if source, ok := n.Pool.Source(bound); ok && source.Home() == q.home {
			q.bound = source.Thread() // a pane binding is already a public ID
		} else if n.Pool != nil && strings.HasPrefix(bound, "c0de-") {
			return PaneMatch{}, false
		}
	}
	if _, _, ok := codexrewrite.TitleName(a.Title); ok || (q.reported != "" && n.hasCodexRewriteCandidate(q.home, q.reported, q.hook, q.bound)) {
		q.taken = strings.Join(slices.Sorted(maps.Keys(taken)), "\x00")
	}
	if n.Pool == nil {
		return n.readCodexPane(q, a, taken), true
	}
	p := n.Reads
	p.Lock()
	if p.pending == nil {
		p.pending = make(map[string]*codexPaneRead)
	}
	read := p.pending[a.PaneID]
	if read != nil {
		select {
		case <-read.done:
			delete(p.pending, a.PaneID)
			if read.query == q {
				p.Unlock()
				return read.result, true
			}
			read = nil
		default:
			if time.Since(read.started) >= cmp.Or(p.retry, codexPaneReadRetry) && p.inflight[a.PaneID] < codexPaneMaxInflight {
				// Cooldown elapsed: allow a fresh bounded lookup while per-pane and global caps hold.
				read = nil
			} else if read.query != q {
				p.Unlock()
				return PaneMatch{}, false
			}
		}
	}
	if read == nil {
		if p.inflight[a.PaneID] >= codexPaneMaxInflight {
			p.Unlock()
			return PaneMatch{}, false
		}
		select {
		case codexPaneReadSlots <- struct{}{}:
		default:
			p.Unlock()
			return PaneMatch{}, false
		}
		if p.inflight == nil {
			p.inflight = make(map[string]int)
		}
		p.inflight[a.PaneID]++
		read = &codexPaneRead{query: q, started: time.Now(), done: make(chan struct{})}
		p.pending[a.PaneID] = read
		var used map[string]host.Agent
		if q.taken != "" {
			used = maps.Clone(taken) // the host merge continues after its wait expires
		}
		paneID := a.PaneID
		go func() {
			defer func() {
				p.Lock()
				if p.inflight[paneID] > 1 {
					p.inflight[paneID]--
				} else {
					delete(p.inflight, paneID)
				}
				p.Unlock()
				<-codexPaneReadSlots
			}()
			read.result = n.readCodexPane(q, a, used)
			close(read.done)
		}()
	}
	p.Unlock()
	if !localpath.WaitWithin(read.done, read.started, deadline, codexhome.DefaultScanWait) {
		return PaneMatch{}, false
	}
	p.Lock()
	if p.pending[a.PaneID] == read {
		delete(p.pending, a.PaneID)
	}
	p.Unlock()
	return read.result, true
}

func (n Identity) readCodexPane(q codexPaneQuery, a host.Agent, taken map[string]host.Agent) PaneMatch {
	qcore := codexhome.NewPaneQuery(q.home, q.reported, q.bound, q.title, q.hook, q.waiting, q.verified, q.moved)
	legacy, pids := n.LegacyHome(), n.codexRewritePIDs(a)
	var reported, hook, bound codexhome.OwnerThread
	if q.reported != "" {
		thread, path := codexhistory.MainThreadRollout(q.home, q.reported)
		reported = codexhome.NewOwnerThread(q.home, thread, path)
	}
	if source, ok := n.Pool.Source(q.hook); ok && source.Home() == q.home {
		hook = codexhome.NewOwnerThread(q.home, source.Thread(), source.Path())
	}
	if source, ok := n.Pool.Source(q.bound); ok && source.Home() == q.home {
		bound = codexhome.NewOwnerThread(q.home, source.Thread(), source.Path())
	}
	var byID map[string]string
	var byForkParent map[string][]string
	if snap := codexhistory.CacheFor(q.home).Published(); snap != nil {
		byID, byForkParent = snap.ByID, snap.ByForkParent
	}
	ev := codexhome.NewPaneEvidence(legacy, byID, byForkParent, pids, reported, hook, bound)
	m := codexhome.ResolvePane(qcore, a, taken, ev,
		codexhistory.RolloutPath,
		func(home, path string) (string, bool) {
			meta := codexhistory.MetaOf(home, path)
			return meta.ForkedFrom, meta.Sub
		},
		func(pids []int) (map[int][]string, bool) {
			procs := make([]codexdiscovery.Process, len(pids))
			for i, pid := range pids {
				procs[i] = codexdiscovery.Process{PID: pid}
			}
			return n.Source.ScanRolloutFiles(procs)
		},
		n.TitleThread,
		n.ByTitle,
		codexhistory.ThreadTitle,
		codexhistory.ThreadFormerlyNamed,
	)
	match := PaneMatch{ID: m.ID(), Named: m.Named(), Titled: m.Titled()}
	if home, thread, path, ok := m.Registration(); ok && n.Pool != nil {
		// A home the registry refuses names no session.
		if public := n.Pool.Register(home, thread, path); match.Named != "" {
			match.Named = public
		} else {
			match.ID = public
		}
	}
	return match
}

func (n Identity) hasCodexRewriteCandidate(home, reported, hook, bound string) bool {
	if snap := codexhistory.CacheFor(home).Published(); snap != nil && len(snap.ByForkParent[reported]) > 0 {
		return true
	}
	pub := codexhome.SourceID(home, reported, n.LegacyHome())
	return codexhome.RewriteCandidate(pub, hook, bound)
}

func (n Identity) codexRewritePIDs(a host.Agent) []int {
	var pids []int
	add := func(pid int) {
		if pid > 0 && !slices.Contains(pids, pid) {
			pids = append(pids, pid)
		}
	}
	add(a.ForegroundPID)
	if n.Pool != nil {
		rpid, start := n.Pool.PaneProcess(a.PaneID)
		if rpid > 0 && (start == "" || n.Source.ProcessStart(rpid) == start) {
			add(rpid)
		}
	}
	cached, _ := n.Processes.Lookup(a.PaneID)
	if cached.PID > 0 && (cached.Start == "" || procinfo.StartMark(cached.PID) == cached.Start) {
		add(cached.PID)
	}
	return pids
}
