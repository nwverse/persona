package codexdaemon

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// codexArchiveServer is the app-server to archive through: the one running the thread, else any connected one of the
// same home (they share its thread store). nil: none is connected.
func (n *Registry) ArchiveServer(id, home string) *Remote {
	if n == nil {
		return nil
	}
	if c, _, err := n.Owner(id); err == nil {
		return c
	}
	n.mu.Lock()
	var remotes []*Remote
	for _, c := range n.remotes {
		remotes = append(remotes, c)
	}
	n.mu.Unlock()
	for _, c := range remotes {
		c.mu.Lock()
		ok := c.ready && c.spec.Home == home
		c.mu.Unlock()
		if ok {
			return c
		}
	}
	return nil
}

// codexArchiveBusy: a turn is running in the session (a pane working or asking, or a turn on its app-server).
func (n *Registry) ArchiveBusy(id string, c *Remote, thread string) bool {
	if a, live := n.panes.View().AgentOK(id); live && (a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked) {
		return true
	}
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[thread]
	return ok && t.turn != ""
}

func (n *Registry) ArchiveOnServer(ctx context.Context, c *Remote, thread string, archive bool) error {
	cctx, cancel := context.WithTimeout(ctx, ArchiveTimeout)
	defer cancel()
	return c.wire.Call(cctx, ArchiveMethod(archive), map[string]string{"threadId": thread}, nil)
}

// codexArchiveTimeout bounds one archive / unarchive (an app-server answers at once; the command line starts one).
var ArchiveTimeout = 30 * time.Second

func ArchiveMethod(archive bool) string {
	if archive {
		return "thread/archive"
	}
	return "thread/unarchive"
}
