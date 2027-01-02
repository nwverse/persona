package reclaim

import (
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Book owns the evidence for finished terminals. All accesses are under the
// connection lock, including those made by starts and session moves.
type Book struct {
	finishedSince      map[string]finishedClock
	agentTerms         map[string]string
	agentRoots         map[string]bool
	herdrTabMarks      map[string]herdrTabMark
	herdrWorktreeMarks map[string]string
}

// Snapshot gives the next connection a separate copy of the evidence.
func (b *Book) Snapshot() Book {
	return Book{
		maps.Clone(b.finishedSince),
		maps.Clone(b.agentTerms),
		maps.Clone(b.agentRoots),
		maps.Clone(b.herdrTabMarks),
		maps.Clone(b.herdrWorktreeMarks),
	}
}

// Adopt keeps any newer observation the incoming connection has already made.
func (b *Book) Adopt(prev Book) {
	b.finishedSince = merge(b.finishedSince, prev.finishedSince)
	b.agentTerms = merge(b.agentTerms, prev.agentTerms)
	b.agentRoots = merge(b.agentRoots, prev.agentRoots)
	b.herdrTabMarks = merge(b.herdrTabMarks, prev.herdrTabMarks)
	b.herdrWorktreeMarks = merge(b.herdrWorktreeMarks, prev.herdrWorktreeMarks)
}

func merge[V any](current, earlier map[string]V) map[string]V {
	if current == nil {
		return earlier
	}
	for k, v := range earlier {
		if _, seen := current[k]; !seen {
			current[k] = v
		}
	}
	return current
}

func (b *Book) OpenedFor(pane string) string { return b.agentTerms[pane] }
func (b *Book) Worktree(pane string) bool    { return b.agentRoots[pane] }
func (b *Book) Pending(pane string) (server, id string) {
	m := b.herdrTabMarks[pane]
	return m.server, m.id
}
func (b *Book) name(pane, id string) {
	if b.agentTerms[pane] == "agent" {
		b.agentTerms[pane] = id
	}
}
func (b *Book) Rebound(pane, prev, id string) {
	if prev != "" && prev != id && b.agentTerms[pane] == prev && host.ParsePane(pane).Kind == host.Orca {
		delete(b.agentTerms, pane)
	}
}
func (b *Book) MarkWorktree(pane string) {
	if b.agentRoots == nil {
		b.agentRoots = map[string]bool{}
	}
	b.agentRoots[pane] = true
}
func (b *Book) Remember(pane, server, id string) {
	if b.herdrTabMarks == nil {
		b.herdrTabMarks = map[string]herdrTabMark{}
	}
	b.herdrTabMarks[pane] = herdrTabMark{server: server, id: id}
}
func (b *Book) RememberWorktree(pane, server string) {
	if b.herdrWorktreeMarks == nil {
		b.herdrWorktreeMarks = map[string]string{}
	}
	b.herdrWorktreeMarks[pane] = server
}
func (b *Book) Timed(pane string) bool { _, ok := b.finishedSince[pane]; return ok }

// TabToken marks a pane Persona opened for an agent; its value is the session id when the start knew it.
const TabToken = "persona_tab"

// WorktreeToken marks the first shell of a worktree workspace the assistant made for an Agent (#10624): the
// engine opens it with the workspace, and the Agent runs in a tab beside it. The grace-period close takes it once
// every other pane of its workspace is a finished Agent terminal (finished_close.go).
const WorktreeToken = "persona_worktree"

// herdrTabMark is a server-scoped fallback mark recorded only when herdr's pane.report_metadata fails transiently
// (marks.go). Binding it to the herdr server instance (serverID) ensures a herdr restart that reuses pane IDs
// never inherits ownership from before the restart.
type herdrTabMark struct {
	server string
	id     string
}

// finishedClock is when a finished Agent's terminal was first seen at rest with the screen it still shows.
type finishedClock struct {
	since  time.Time
	screen [32]byte
}

// Opened records pane as a terminal Persona opened for session id's Agent ("agent" when the start does
// not know it yet) on an engine that keeps no marks of its own (herdr's are TabToken): the in-memory ownership
// finished_close.go, KeptPane and Close finished terminals need there (Owner).
func (n local) Opened(launch host.Launcher, pane host.PaneRef, id string) {
	if pane.ID == "" {
		return
	}
	if _, marks := launch.(host.MetadataReporter); marks {
		return
	}
	if id == "" {
		id = "agent"
	}
	n.mu.Lock()
	if n.book.agentTerms == nil {
		n.book.agentTerms = map[string]string{}
	}
	n.book.agentTerms[pane.String()] = id
	n.mu.Unlock()
}

// reconcileHerdrTabMarks retries any pending server-scoped herdr persona_tab marks and returns the marks confirmed to
// belong to the current herdr server instance. Marks from an older server instance are dropped immediately so reused
// pane IDs after a herdr restart never inherit pre-restart ownership.
func (n Flow) reconcileHerdrTabMarks(ctx context.Context) map[string]string {
	n.mu.Lock()
	if len(n.book.herdrTabMarks) == 0 {
		n.mu.Unlock()
		return nil
	}
	pending := maps.Clone(n.book.herdrTabMarks)
	n.mu.Unlock()

	hh, ok := n.hosts.Get(host.Herdr).(markReporter)
	if !ok || hh == nil {
		return nil
	}
	valid := map[string]string{}
	for pane, mark := range pending {
		ref := host.ParsePane(pane)
		cur := hh.ServerID(ctx, ref)
		if cur == "" {
			continue
		}
		if cur != mark.server {
			n.mu.Lock()
			if curMark, ok := n.book.herdrTabMarks[pane]; ok && curMark == mark {
				delete(n.book.herdrTabMarks, pane)
			}
			n.mu.Unlock()
			continue
		}
		valid[pane] = mark.id
		if err := hh.ReportMetadata(ctx, ref, "persona", map[string]*string{TabToken: &mark.id}); err == nil {
			n.mu.Lock()
			if curMark, ok := n.book.herdrTabMarks[pane]; ok && curMark == mark {
				delete(n.book.herdrTabMarks, pane)
			}
			n.mu.Unlock()
		}
	}
	return valid
}

// reconcileHerdrWorktreeMarks retries any pending server-scoped herdr persona_worktree marks and returns those
// confirmed to belong to the current herdr server instance. Marks from an older server instance are dropped
// immediately so reused pane IDs after a herdr restart never inherit pre-restart ownership.
func (n Flow) reconcileHerdrWorktreeMarks(ctx context.Context) map[string]bool {
	n.mu.Lock()
	if len(n.book.herdrWorktreeMarks) == 0 {
		n.mu.Unlock()
		return nil
	}
	pending := maps.Clone(n.book.herdrWorktreeMarks)
	n.mu.Unlock()

	hh, ok := n.hosts.Get(host.Herdr).(markReporter)
	if !ok || hh == nil {
		return nil
	}
	valid := map[string]bool{}
	mark := "1"
	for pane, server := range pending {
		ref := host.ParsePane(pane)
		cur := hh.ServerID(ctx, ref)
		if cur == "" {
			continue
		}
		if cur != server {
			n.mu.Lock()
			if curServer, ok := n.book.herdrWorktreeMarks[pane]; ok && curServer == server {
				delete(n.book.herdrWorktreeMarks, pane)
			}
			n.mu.Unlock()
			continue
		}
		valid[pane] = true
		if err := hh.ReportMetadata(ctx, ref, "persona", map[string]*string{WorktreeToken: &mark}); err == nil {
			n.mu.Lock()
			if curServer, ok := n.book.herdrWorktreeMarks[pane]; ok && curServer == server {
				delete(n.book.herdrWorktreeMarks, pane)
			}
			n.mu.Unlock()
		}
	}
	return valid
}

// Owner is the mark of a pane Persona opened for an Agent: the session id it was opened for, "agent" when
// the start did not know it yet, "" for a pane the user opened. herdr's persona_tab token, else the node's own record
// on an engine that keeps no marks. On Orca a matching creation receipt can restore the mark after a node restart.
// n.mu is held.
func (n *Book) Owner(state *record.Store, v panes.View, p host.Agent) string {
	if id := p.Tokens[TabToken]; id != "" {
		return id
	}
	id := n.agentTerms[p.PaneID]
	if host.ParsePane(p.PaneID).Kind != host.Orca {
		return id
	}
	bound := v.Session(p.PaneID)
	if id == "" {
		// After a node restart there is no live mark; only a matching receipt
		// may restore one. A binding alone never owns a terminal.
		return orcaFinishedOwner(state, p, bound, "")
	}
	if bound != "" && id != "agent" && bound != id {
		return ""
	}
	return orcaFinishedOwner(state, p, id, id)
}

// orcaFinishedOwner checks the saved receipt against the snapshot. Use
// fallback only for upstream's live marks that have no saved receipt. n.mu held.
func orcaFinishedOwner(state *record.Store, p host.Agent, id, fallback string) string {
	if !nodeclient.ValidSessionID(id) {
		return fallback
	}
	st, _ := state.Get(id)
	if st.OrcaTerminal() == nil {
		return fallback
	}
	if !orca.OwnerMatchesAgent(OrcaOwner(*st.OrcaTerminal()), st.Pane(), p) {
		return ""
	}
	return id
}

// KeptPane is the pane session id's agent left behind: one Persona opened for it (TabToken, or the node's own
// record on Orca: Owner), with no agent in it now. ok false when there is none (the user closed it, or a
// herdr restart dropped its mark, or a node restart the node's record).
func (n local) KeptPane(id string) (p host.Agent, ok bool) {
	if !nodeclient.ValidSessionID(id) {
		return p, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	inUse := map[string]bool{}
	for _, a := range v.Agents() {
		inUse[a.PaneID] = true
	}
	for _, l := range v.Layouts() {
		for q := range l.Panes() {
			if q.PaneID != "" && n.book.Owner(n.state, v, q) == id && q.Agent == "" && !inUse[q.PaneID] {
				return q, true
			}
		}
	}
	return p, false
}

// CloseWorktreeShells closes the first shell of an Agent's worktree in workspace ws (markWorktreeShell) once the
// Agent's own tab (keep) is open there: an empty tab next to the Agent's otherwise stays until the Agent finishes
// (finishedPanes). Only a shell worktreeShellLocked still passes (no Agent in it or bound to it, nobody watching it) of
// the host's last snapshot is closed; a failed close leaves it for finishedPanes.
func (n Flow) CloseWorktreeShells(ctx context.Context, launch host.Launcher, ws, keep string) {
	h, ok := launch.(host.Host)
	if !ok {
		return
	}
	org, ok := h.(host.Organizer)
	if !ok {
		return
	}
	_, marks := h.(host.MetadataReporter)
	var herdrWorktreeMarks map[string]bool
	if h.Kind() == host.Herdr {
		herdrWorktreeMarks = n.reconcileHerdrWorktreeMarks(ctx)
	}
	var shells []host.Agent
	n.mu.Lock()
	v := n.panes.View()
	inUse := map[string]bool{}
	for _, a := range v.Agents() {
		inUse[a.PaneID] = true
	}
	l, _ := v.LayoutOf(h.Kind())
	for p := range l.Panes() {
		if p.WorkspaceID == ws && p.PaneID != "" && p.PaneID != keep && n.worktreeShellLocked(v, p, marks, inUse, herdrWorktreeMarks) {
			shells = append(shells, p)
		}
	}
	n.mu.Unlock()
	for _, p := range shells {
		if err := org.Close(ctx, n.hosts.Ref(p.PaneID), p.WorkspaceID, p.TabID); err != nil {
			continue
		}
		n.mu.Lock()
		delete(n.book.agentRoots, p.PaneID)
		delete(n.book.herdrWorktreeMarks, p.PaneID)
		n.mu.Unlock()
	}
}

type markReporter interface {
	host.MetadataReporter
	ServerID(context.Context, host.PaneRef) string
}
