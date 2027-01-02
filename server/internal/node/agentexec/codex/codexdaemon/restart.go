package codexdaemon

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

func (n *Registry) restartCodexDaemon(ctx context.Context, home string) error {
	dir := n.DaemonDir()
	if dir == "" {
		return errors.New("no stable working directory for the Codex daemon")
	}
	cli := n.activity.DaemonCLI()
	if cli == "" {
		return exec.ErrNotFound
	}
	return RestartDaemon(ctx, cli, dir, home)
}

// A shared app-server daemon (0.163 and later) that is still running but whose control socket is gone takes no new
// client: every plain `codex` then exits with "failed to connect to …/app-server-control.sock: No such file or
// directory", printing the tail of the daemon's own log first (old lines, other ports), and a start from the phone
// waits its full minute for a thread that never comes. The socket lives in /tmp (codex-daemon-<uid>), where a cleanup
// can remove it under a daemon that runs for weeks (2026-11-14). The daemon keeps its existing clients, so a
// `codex exec` check and the node's own connection still work; only new TUIs fail.

// HealDaemonSocket keeps the original refusal on any uncertainty. Even a failed
// attempt reserves the interval so periodic discovery cannot restart in a loop.
func (r *Registry) HealDaemonSocket(ctx context.Context, home string) error {
	if r == nil {
		return SocketGone(home, nil)
	}
	home = canonicalCodexHome(home, r.home)
	gone := SocketGone(home, nil)
	if gone == nil {
		return nil
	}
	if ctx.Err() != nil || r.HomeHasActiveTurn(home) || !r.reserveRestart(home) {
		return gone
	}
	// A hook or a daemon notification may have arrived during the first scan.
	if r.HomeHasActiveTurn(home) || ctx.Err() != nil {
		return gone
	}
	restart := r.restart
	if restart == nil {
		restart = r.restartCodexDaemon
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := restart(rctx, home); err != nil {
		r.logf("codex daemon restart: %v", err)
		return gone
	}
	if SocketGone(home, nil) != nil {
		return gone
	}
	r.reconnectHome(home)
	return nil
}

func (r *Registry) reserveRestart(home string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.daemonRestarts[home]) < RestartInterval {
		return false
	}
	if r.daemonRestarts == nil {
		r.daemonRestarts = map[string]time.Time{}
	}
	r.daemonRestarts[home] = time.Now()
	return true
}

func (r *Registry) reconnectHome(home string) {
	// Resolve aliases outside the pool lock. Only retire the generation we inspected.
	var stale []*Remote
	for _, c := range r.Remotes() {
		if canonicalCodexHome(c.spec.Home, r.home) == home {
			stale = append(stale, c)
		}
	}
	r.mu.Lock()
	retired := stale[:0]
	for _, c := range stale {
		id := c.spec.ID
		if r.remotes[id] == c {
			c.queues.Retire()
			delete(r.remotes, id)
			r.retryBook.Forget(id)
			retired = append(retired, c)
		}
	}
	r.mu.Unlock()
	for _, c := range retired {
		c.close()
	}
	select {
	case r.reconnect <- struct{}{}:
	default:
	}
	r.Notify()
}
