package codexdaemon

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type PreparedThread struct {
	server      *Remote
	raw, public string
	path        string
}

func (t *PreparedThread) AttachArgs(argv []string) []string {
	return codexstart.AttachArgs(argv, t.server.spec.Endpoint, t.raw)
}

// sendFirst sends a new thread its first message, once, over the connection that made it, whichever others list the
// thread by now. That connection gone, any other that has the thread is asked as for every message; while there is none,
// the message waits (codexstart.SendFirst). began: when the start did.
func (t *PreparedThread) SendFirst(ctx context.Context, text string, began time.Time) error {
	n, own := t.server.pool, context.WithValue(ctx, sessionexec.RouteKey{}, proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: remoteRouteID(t.server)})
	return codexstart.SendFirst(ctx, began, func() (nobody bool, err error) {
		err = n.Send(own, t.public, text, nil)
		if route, ok := errors.AsType[*rpc.Error](err); !ok || route.Code != codeRouteUnavailable {
			return false, err
		}
		if _, _, err = n.Owner(t.public); errors.Is(err, ErrNoOwner) {
			if src, ok := n.Source(t.public); !ok || !n.desktop.Chat(src) { // the Codex App may have it
				return true, ownerRefusal(err, "")
			}
		}
		return false, n.Send(ctx, t.public, text, nil)
	})
}

func (t *PreparedThread) Discard() {
	c := t.server
	c.mu.Lock()
	if c.discardedStarts == nil {
		c.discardedStarts = map[string]time.Time{}
	}
	c.discardedStarts[t.raw] = time.Now()
	c.queues.Forget(c.threads[t.raw].publicID)
	delete(c.threads, t.raw)
	c.mu.Unlock()
	r := c.pool
	r.mu.Lock()
	delete(r.threads, codexhome.SourceID(c.spec.Home, t.raw, r.config.LegacyHome))
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	params := map[string]string{"threadId": t.raw}
	_ = c.wire.Call(ctx, "thread/unsubscribe", params, nil)
	// A history read can leave an empty rollout. Use Codex's reversible archive
	// operation so that the abandoned start is also removed from active history.
	if codexstart.RolloutExists(t.path) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.wire.Call(ctx, "thread/archive", params, nil); err != nil {
			c.pool.logf("codex %s: archive unused thread: %v", t.raw, err)
		}
	}
	c.pool.Notify()
}

func (thread *PreparedThread) InjectHandoff(ctx context.Context, text string) error {
	type item struct {
		Type    string              `json:"type"`
		Role    string              `json:"role"`
		Content []map[string]string `json:"content"`
	}
	return thread.server.wire.Call(ctx, "thread/inject_items", struct {
		ThreadID string `json:"threadId"`
		Items    []item `json:"items"`
	}{thread.raw, []item{{"message", "user", []map[string]string{{"type": "input_text", "text": text}}}}}, nil)
}

func (t *PreparedThread) Raw() string    { return t.raw }
func (t *PreparedThread) Public() string { return t.public }
func (t *PreparedThread) Path() string   { return t.path }

// ReadyForReview follows a resident handoff only to the same server, before
// asking whether a first turn already exists.
func (t *PreparedThread) ReadyForReview(r *Registry) bool {
	if r != t.server.pool {
		prev := t.server.spec
		t.server = r.readyStartRemote(prev.Home, prev.Endpoint)
	}
	return t.server != nil && !codexstart.HasTurn(t.raw, t.server.wire.Call)
}
func (t *PreparedThread) Used(r *Registry, session string) bool {
	c, thread, err := r.Owner(session)
	if err != nil {
		c = t.server
	}
	return thread.turn != "" || !codexstart.Unused(t.path, transcript.OpenRollout) || codexstart.HasTurn(t.raw, c.wire.Call)
}

// KeepRollout prevents cleanup from removing a segment another writer may still use.
func (t *PreparedThread) KeepRollout() { t.path = "" }
