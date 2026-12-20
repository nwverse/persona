package hubedge

import (
	"context"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
)

// DrainWait bounds how long a released slot lets the requests it is answering finish before its stop goes on and its
// manager stops. A policy budget inside the hub's own stop budget, not a measurement.
const DrainWait = 2 * time.Second

// drain is the HTTP servers a slot answers on, and their connections with a request under way, for its release.
type drain struct {
	mu      sync.Mutex
	servers []*http.Server
	busy    map[net.Conn]struct{} // connections answering a request (http.StateActive)
	idle    chan struct{}         // closed once busy is empty, while Drain waits
	begun   bool
}

// Serve records an HTTP server this slot answers on, before it serves: a release drains it first (Drain). It takes
// over srv.ConnState and calls a hook that was already set.
func (s *Slot) Serve(srv *http.Server) {
	if s == nil {
		return
	}
	d := &s.drain
	d.mu.Lock()
	d.servers = append(d.servers, srv)
	d.mu.Unlock()
	hook := srv.ConnState
	srv.ConnState = func(c net.Conn, state http.ConnState) {
		d.track(c, state)
		if hook != nil {
			hook(c, state)
		}
	}
}

func (d *drain) track(c net.Conn, state http.ConnState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if state == http.StateActive {
		if d.busy == nil {
			d.busy = map[net.Conn]struct{}{}
		}
		d.busy[c] = struct{}{}
		return
	}
	delete(d.busy, c) // new (nothing read yet), idle, hijacked (a websocket, which the stop closes) or closed
	if len(d.busy) == 0 && d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
}

// Drain is a released slot's first step, before its stop (docs/operations/hub-restart.md "Blue-green switching: the
// hub's edge"). The edge holds new connections, but a connection a client already has stays on this slot, so the
// servers Serve recorded begin their graceful shutdown now: they stop listening, send HTTP/2 GOAWAY, close idle
// HTTP/1 connections and close an answering one after its answer. A client's next request then opens a new
// connection, which the edge holds for the next slot. Drain returns once the requests already under way are answered,
// at most within later, so they finish while the manager is still up. Later calls, and a slot that recorded no
// server, return at once.
func (s *Slot) Drain(within time.Duration) {
	if s == nil {
		return
	}
	d := &s.drain
	d.mu.Lock()
	if d.begun || len(d.servers) == 0 {
		d.begun = true
		d.mu.Unlock()
		return
	}
	d.begun = true
	servers := slices.Clone(d.servers)
	var idle chan struct{}
	if len(d.busy) > 0 {
		idle = make(chan struct{})
		d.idle = idle
	}
	d.mu.Unlock()
	// A context that has already ended: Shutdown closes the listeners, starts GOAWAY and closes the idle connections,
	// then returns instead of polling. The answering connections close after their answers (keep-alives are off).
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(done)
	}
	if idle == nil {
		return
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case <-idle:
	case <-timer.C:
	}
}

// AfterDrain returns at once unless Drain closed this slot's servers; then it returns when ctx ends. A server's Serve
// that returned http.ErrServerClosed for the drain waits here for the stop that follows the release.
func (s *Slot) AfterDrain(ctx context.Context) {
	if s == nil {
		return
	}
	s.drain.mu.Lock()
	begun := s.drain.begun && len(s.drain.servers) > 0
	s.drain.mu.Unlock()
	if begun {
		<-ctx.Done()
	}
}
