package sessionlist

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// familyNote is an omp pane in this pass and the session it reports, empty while it is listed by its fallback id.
type familyNote struct {
	pane    string
	session string
}

// familySeenPane is what the node remembers of an omp pane: when it was first seen (zero: it was there when the node
// started) and the last session it reported.
type familySeenPane struct {
	seen    time.Time
	session string
}

// noteFamilyPanes remembers each omp pane, whether it is listed by its fallback id (omp-w1-p2) or by its session, and
// forgets the panes gone. Claude's own first-seen map is paneSeen (panes_bind.go); this one is omp's, so a stopped
// session's file can be told from the one a live omp is writing (omp_history.go), also when a pane's session id goes
// missing again after it was reported. A pane that reports another session than before was first seen now: what its
// directory had before is not its file.
func (b *Book) noteFamilyPanes(mu *sync.Mutex, notes []familyNote) {
	mu.Lock()
	defer mu.Unlock()
	first := b.familySeen == nil
	if first {
		b.familySeen = map[string]familySeenPane{}
	}
	now, here := time.Now(), make(map[string]bool, len(notes))
	for _, a := range notes {
		here[a.pane] = true
		e, ok := b.familySeen[a.pane]
		switch {
		case !ok && first:
			e = familySeenPane{session: a.session}
		case !ok:
			e = familySeenPane{seen: now, session: a.session}
		case a.session != "" && e.session != "" && a.session != e.session:
			e = familySeenPane{seen: now, session: a.session}
		case a.session != "":
			e.session = a.session
		}
		b.familySeen[a.pane] = e
	}
	for p := range b.familySeen {
		if !here[p] {
			delete(b.familySeen, p)
		}
	}
}

// FallbackPanes is called under the same connection lock as noteFamilyPanes.
func (b *Book) FallbackPanes(view panes.View) []light.LivePane {
	var out []light.LivePane
	for id, a := range view.Agents() {
		if a.PaneID == "" || a.Agent != light.AgentOmp || nodeclient.ValidSessionID(id) {
			continue
		}
		e := b.familySeen[a.PaneID]
		out = append(out, light.LivePane{Dir: a.Cwd, Seen: e.seen, Session: e.session})
	}
	return out
}
