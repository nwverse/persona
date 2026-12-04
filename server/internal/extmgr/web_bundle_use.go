package extmgr

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type webBundleUses struct {
	mu     sync.Mutex
	active map[*WebBundleLease]struct{}
}

// WebBundleLease is the lifetime of a custom page instance and its pending
// confirmations. A runtime must bind its work to Context and check the lease
// when dispatching a privileged action or consuming a confirmation.
type WebBundleLease struct {
	manager *Manager
	use     extwire.WebBundleUse
	ctx     context.Context
	cancel  context.CancelFunc
}

func (h *Manager) OpenWebBundleUse(ctx context.Context, use extwire.WebBundleUse) (*WebBundleLease, error) {
	if h.opts.Hub == nil {
		return nil, errBusOffline
	}
	ctx, cancel := context.WithCancel(ctx)
	l := &WebBundleLease{manager: h, use: use, ctx: ctx, cancel: cancel}
	s := &h.webBundleUses
	s.mu.Lock()
	if s.active == nil {
		s.active = make(map[*WebBundleLease]struct{})
	}
	s.active[l] = struct{}{}
	s.mu.Unlock()
	if h.opts.Connection != nil {
		if peer, ok := h.opts.Connection().(*rpc.Peer); ok {
			go l.watchConnection(peer.Done())
		}
	}
	// Register first so a concurrent revocation cancels this use or is seen
	// by the authoritative check before anything starts.
	if err := l.Check(); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func (l *WebBundleLease) watchConnection(disconnected <-chan struct{}) {
	select {
	case <-disconnected:
	case <-l.ctx.Done():
	}
	l.Close()
}

func (l *WebBundleLease) Context() context.Context { return l.ctx }

func (l *WebBundleLease) Check() error {
	if err := l.ctx.Err(); err != nil {
		return err
	}
	if _, err := buswire.Call(l.ctx, l.manager.opts.Hub, extwire.WebBundleUseMethod, l.use); err != nil {
		return err
	}
	return l.ctx.Err()
}

func (l *WebBundleLease) Close() {
	l.cancel()
	s := &l.manager.webBundleUses
	s.mu.Lock()
	delete(s.active, l)
	s.mu.Unlock()
}

func (s *webBundleUses) cancel(grant extwire.WebBundleGrantID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for l := range s.active {
		if grant == "" || grant == l.use.GrantID {
			l.cancel()
			delete(s.active, l)
		}
	}
}
