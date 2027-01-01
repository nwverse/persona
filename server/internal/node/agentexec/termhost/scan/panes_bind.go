package scan

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// PanePIDRetry bounds a negative cache entry while configured directories load.
const PanePIDRetry = 5 * time.Second

// ProbePID reads the host only when the prior observation has expired. A
// failed read keeps the previous pid and timestamp. A successful empty read
// has its own short lifetime, unless the pane has just appeared.
func (n Inventory) ProbePID(pane string, pid int, checked time.Time, fresh bool, dirs interface {
	SessionFileInfo(int) (string, os.FileInfo, bool)
}, live func(int) bool) (int, time.Time) {
	retry := PanePIDRetry
	if fresh {
		retry = 0
	}
	if time.Since(checked) <= time.Minute && (pid != 0 || time.Since(checked) <= retry) {
		return pid, time.Time{}
	}
	h, ref := n.hosts.Pane(pane)
	if h == nil {
		return pid, time.Time{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	pids, err := h.PaneProcesses(ctx, ref)
	cancel()
	if err != nil {
		return pid, time.Time{}
	}
	at := time.Now()
	for _, candidate := range pids {
		if live(candidate) {
			return candidate, at
		}
	}
	for _, candidate := range pids {
		if _, _, found := dirs.SessionFileInfo(candidate); found {
			return candidate, at
		}
	}
	return 0, at
}

// Bindings borrows the connection's lock and durable session records. The
// pane book remains the sole writer of identity and readonly grant bindings.
type Bindings struct {
	mu        *sync.Mutex
	panes     *panes.PaneBook
	terminals *reclaim.Book
	state     *record.Store
	grants    panes.GrantStore
	owned     func(string) bool
}

func NewBindings(mu *sync.Mutex, book *panes.PaneBook, marks *reclaim.Book, state *record.Store, grants panes.GrantStore, owned func(string) bool) Bindings {
	return Bindings{mu, book, marks, state, grants, owned}
}

// Bind records that session id was just seen to run in pane at the time seen tells, zero when its agent is not
// up yet. A session that takes the pane over has it as its RanAt, but not a process of the node's own: an assistant's
// pane is only the one the node was started in, and observedRunning leaves it out too.
func (n Bindings) Bind(pane, id string, seen func() time.Time) string {
	if pane == "" || (!nodeclient.ValidSessionID(id) && !cursor.EIsCursorSessionID(id)) {
		return ""
	}
	return n.state.RecordBinding(id, pane, func(record func(time.Time)) string {
		n.mu.Lock()
		defer n.mu.Unlock()
		prev := n.panes.Bind(n.grants, pane, id)
		n.terminals.Rebound(pane, prev, id)
		if prev == id || n.owned(id) {
			record(time.Time{})
		} else {
			record(seen())
		}
		return prev
	})
}

// Reissue serves a Herdr restore reissue through the pane book's atomic bind. The state record's seen
// timestamp is written only when the book granted the token; a pane already held by another session is left
// untouched (no rebind, no revoke of the current grant, no bind of the late token).
func (n Bindings) Reissue(token, pane, session string, grace time.Duration, seen func() time.Time) bool {
	if pane == "" || (!nodeclient.ValidSessionID(session) && !cursor.EIsCursorSessionID(session)) {
		return false
	}
	granted := false
	n.state.RecordBinding(session, pane, func(record func(time.Time)) string {
		n.mu.Lock()
		defer n.mu.Unlock()
		previous, ok := n.panes.BindGrantOnReissue(n.grants, token, pane, session, grace)
		if !ok {
			return previous
		}
		granted = true
		if previous == session || n.owned(session) {
			record(time.Time{})
		} else {
			record(seen())
		}
		return previous
	})
	return granted
}

// Observe reads the current pane book under the node lock for a scan write: it reports the pane holder, id's
// own placement and the seen instant; the storage layer writes the record from these values while holding the
// persistence lock.
func (n Bindings) Observe(pane, id string, seen func() time.Time, found func(holder, at string, ran time.Time)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	at := v.PaneOf(id, pane)
	var ran time.Time
	if at != "" && !n.owned(id) {
		ran = seen()
	}
	found(v.Session(pane), at, ran)
}

// Forget drops every binding of pane, a tab the engine just made: the node's, with a row that waited there, and the
// pane an older session's record keeps, which the hub hands back on every connection (record.Store.Panes). herdr numbers its
// workspaces again after a restart: a Codex started there was listed as the older session, left as an extra row (#14682).
func (n Bindings) Forget(pane string) {
	if pane == "" {
		return
	}
	n.mu.Lock()                        // a binding under way writes its record first, for the look below to find (record.Store.RecordBinding)
	n.panes.ForgetPane(n.grants, pane) // the row's record is among those below
	n.mu.Unlock()
	if n.state != nil {
		n.state.ForgetTab(pane)
	}
}
