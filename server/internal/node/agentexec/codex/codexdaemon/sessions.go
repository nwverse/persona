package codexdaemon

import (
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Registry) LastRow(id string) (proto.Session, bool) {
	if n == nil {
		return proto.Session{}, false
	}
	n.mu.Lock()
	row, ok := n.lastRows[id]
	n.mu.Unlock()
	return row, ok
}

func (n *Registry) LastPaneRow(id string) (proto.Session, bool) {
	if n == nil {
		return proto.Session{}, false
	}
	n.mu.Lock()
	row, ok := n.lastPaneRows[id]
	n.mu.Unlock()
	return row, ok
}

func (n *Registry) BeginList() uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.listSeq++
	return n.listSeq
}
func (n *Registry) ListSnapshot(cfg proto.CodexConfig) (map[string]proto.Session, map[string]Source, codexhome.WriterSnapshot, *codexhome.ListCoverage, map[string]string, map[string]string) {
	n.mu.Lock()
	previous := maps.Clone(n.lastRows)
	sources := make(map[string]Source, len(n.threads))
	writers := n.writers
	coverage := codexhome.NewListCoverage(cfg.Homes, n.listedHomes, n.liveHomeProcs,
		writers.Observed() && (cfg.Discovery == nil || *cfg.Discovery))
	for k, v := range n.threads {
		sources[k] = v
		coverage.Thread(v.home)
	}
	for _, c := range n.remotes {
		coverage.Activate(c.spec.Home)
	}

	liveRollouts := maps.Clone(n.liveRollouts)
	liveEndpoints := maps.Clone(n.liveEndpoints)
	n.mu.Unlock()

	return previous, sources, writers, coverage, liveRollouts, liveEndpoints
}
func (n *Registry) SavePaneRows(rows []proto.Session, agents map[string]host.Agent, unavailable map[string]bool) {
	if n == nil {
		return
	}
	var next map[string]proto.Session
	n.mu.Lock()
	prev := n.lastPaneRows
	for i := range rows {
		s := &rows[i]
		a, live := agents[s.SessionID]
		if !live || s.Agent != "codex" || s.PaneID == "" || s.PaneID != a.PaneID {
			continue
		}
		if unavailable[s.SessionID] {
			if p, ok := prev[s.SessionID]; ok && p.PaneID == a.PaneID {
				if next == nil {
					next = make(map[string]proto.Session, len(prev))
				}
				next[s.SessionID] = p
			}
			continue
		}
		if next == nil {
			next = make(map[string]proto.Session, max(len(prev), 1))
		}
		next[s.SessionID] = *s
	}
	n.lastPaneRows = next
	n.mu.Unlock()
}

// Overlapping session list requests may finish out of order. Only the newest completed
// inventory may change the set of question sources or mark a home unreadable.
func (r *Registry) PublishList(seq uint64, coverage *codexhome.ListCoverage, archives codexask.ArchiveCheck, unavailable map[string]bool, homes map[string]string, refreshing map[string]bool, rows map[string]proto.Session, sources map[string]Source) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq <= r.savedSeq {
		return
	}
	homeUnavailable := func(home string) bool { _, ok := homes[home]; return home != "" && ok }
	unknown := make(map[string]bool)
	for id, src := range r.desktopAsks {
		if r.exits != nil && r.exits.IsExited(id) {
			continue
		}
		if homeUnavailable(src.home) || unavailable[id] {
			sources[id], unknown[id] = src, true
		}
	}
	if coverage != nil {
		r.listedHomes = coverage.Published(func(h string) bool {
			return homeUnavailable(h) || refreshing[h]
		})
	}
	r.archivedQuestions, r.archivedThrough = archives.Confirmed()
	r.lastRows, r.desktopAsks, r.unknownDesktopAsks, r.savedSeq = rows, sources, unknown, seq
}

func (r *Registry) DesktopRunning(home string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.desktopHomes[home]
}
func (r *Registry) ArchivedQuestions() ([]proto.CodexSessionID, map[proto.CodexSessionID]time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.archivedQuestions), maps.Clone(r.archivedThrough)
}
func (r *Registry) QuestionUnknown(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unknownDesktopAsks[id]
}
func (n *Registry) QuestionSources(only string) map[string]Source {
	sources := map[string]Source{}
	if n != nil {
		n.mu.Lock()
		defer n.mu.Unlock()
		for id, src := range n.desktopAsks {
			if n.exits != nil && n.exits.IsExited(id) {
				continue
			}
			if only == "" || id == only {
				sources[id] = src
			}
		}
	}
	return sources
}
