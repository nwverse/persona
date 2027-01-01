package reclaim

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

type terminalClaim interface {
	ClaimTerminalOwner(pane, id string) *recordwire.OrcaTerminal
}

// MarkTab marks pane as one Persona opened for session id (empty when not known yet): herdr's persona_tab
// token, or, on an engine that keeps no marks (Orca), the node's own record.
func (n local) MarkTab(ctx context.Context, launch host.Launcher, pane host.PaneRef, id string) {
	if pane.ID == "" {
		return
	}
	if id == "" {
		id = "agent"
	}
	r, ok := launch.(host.MetadataReporter)
	if !ok {
		n.Opened(launch, pane, id)
		return
	}
	if err := r.ReportMetadata(ctx, pane, "persona", map[string]*string{TabToken: &id}); err != nil {
		if hh, ok := launch.(markReporter); ok {
			n.noteHerdrTabMark(ctx, hh, pane, id)
		}
		return
	}
	n.clearHerdrTabMark(pane.String())
}

func (n local) noteHerdrTabMark(ctx context.Context, hh markReporter, pane host.PaneRef, id string) {
	if hh == nil || pane.ID == "" || id == "" {
		return
	}
	server := hh.ServerID(ctx, pane)
	if server == "" {
		return
	}
	n.mu.Lock()
	n.book.Remember(pane.String(), server, id)
	n.mu.Unlock()
}

func (n local) clearHerdrTabMark(pane string) {
	n.mu.Lock()
	delete(n.book.herdrTabMarks, pane)
	n.mu.Unlock()
}

// RestoreTab re-reports persona_tab for a Persona-opened herdr pane (e.g. after a herdr server restart dropped
// metadata tokens or after a transient ReportMetadata failure).
func (n local) RestoreTab(ctx context.Context, hh markReporter, pane, id string) {
	if hh == nil || pane == "" || id == "" {
		return
	}
	ref := host.ParsePane(pane)
	if ref.Kind != host.Herdr || ref.ID == "" {
		return
	}
	if err := hh.ReportMetadata(ctx, ref, "persona", map[string]*string{TabToken: &id}); err != nil {
		n.noteHerdrTabMark(ctx, hh, ref, id)
		return
	}
	n.clearHerdrTabMark(pane)
}

// MoveTab updates persona_tab when a session in a Persona-opened herdr pane moves to a new
// session ID (such as Claude /clear). Panes Persona did not open (user panes, Run Agent Here) are never marked.
func (n local) MoveTab(ctx context.Context, hh markReporter, pane, prevID, newID string) {
	if hh == nil || pane == "" || !nodeclient.ValidSessionID(newID) || host.ParsePane(pane).Kind != host.Herdr {
		return
	}
	owned := false
	n.mu.Lock()
	v := n.panes.View()
	l, _ := v.LayoutOf(host.Herdr)
	for p := range l.Panes() {
		if p.PaneID == pane && p.Tokens[TabToken] != "" {
			owned = true
			break
		}
	}
	pending, _ := n.book.Pending(pane)
	n.mu.Unlock()
	if !owned && pending != "" {
		cur := hh.ServerID(ctx, host.ParsePane(pane))
		n.mu.Lock()
		if server, _ := n.book.Pending(pane); cur != "" && server == cur {
			owned = true
		}
		n.mu.Unlock()
	}
	if !owned && nodeclient.ValidSessionID(prevID) {
		if st, ok := n.state.Get(prevID); ok && st.PersonaTab() && st.Pane() == pane {
			owned = true
		}
	}
	if !owned {
		return
	}
	n.RestoreTab(ctx, hh, pane, newID)
	if n.state != nil {
		n.state.MarkHerdrTab(newID, pane)
	}
}

// namePersonaTab gives a pane Persona marked before its session was known ("agent": a Codex start, whose thread id
// comes once Codex runs) the session id (#10111): the mark then names the session as a Claude start's does, so the
// terminal is the session's kept shell (KeptPane) and the grace-period close takes the session's recovery lock. A pane
// with no mark, or one naming another session, is left as it is.
func (n Flow) NameTab(ctx context.Context, pane, id string) {
	if pane == "" || !nodeclient.ValidSessionID(id) {
		return
	}
	n.mu.Lock()
	n.book.name(pane, id)
	n.mu.Unlock()
	if host.ParsePane(pane).Kind == host.Orca {
		if h, ok := n.hosts.Get(host.Orca).(terminalClaim); ok {
			if owner := h.ClaimTerminalOwner(pane, id); owner != nil {
				n.state.MarkOrcaTab(id, pane, *owner)
			}
		}
		return
	}
	h, ref := n.hosts.Pane(pane)
	r, ok := h.(host.MetadataReporter)
	if !ok {
		return
	}
	n.mu.Lock()
	mark, found := "", false
	for _, l := range n.panes.View().Layouts() {
		for p := range l.Panes() {
			if p.PaneID == pane {
				mark, found = p.Tokens[TabToken], true
			}
		}
	}
	pendingServer, _ := n.book.Pending(pane)
	n.mu.Unlock()
	if found && mark != "agent" {
		// Allow repairing an empty mark only when Persona itself opened this pane (pending ReportMetadata fallback
		// on the same herdr server, or saved PersonaTab ownership for this session/pane).
		repair := false
		if mark == "" {
			if hh, ok := r.(markReporter); ok && pendingServer != "" {
				if cur := hh.ServerID(ctx, ref); cur != "" && cur == pendingServer {
					repair = true
				}
			}
			if !repair {
				if st, ok := n.state.Get(id); ok && st.PersonaTab() && st.Pane() == pane {
					repair = true
				}
			}
		}
		if !repair {
			return
		}
	}
	if err := r.ReportMetadata(ctx, ref, "persona", map[string]*string{TabToken: &id}); err != nil {
		if hh, ok := r.(markReporter); ok {
			n.noteHerdrTabMark(ctx, hh, ref, id)
		}
		return
	}
	n.clearHerdrTabMark(pane)
}
