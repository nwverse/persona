package portscan

import (
	"context"
	"net"
	"sync"

	"github.com/nwverse/persona/server/internal/localport"
)

// DialFunc dials a local TCP port on this machine.
type DialFunc func(ctx context.Context, port int, addr string) (net.Conn, error)

var (
	dialMu sync.RWMutex
	dialFn DialFunc = localport.Dial
)

// DialPort reaches a listening TCP port on this machine using localport.Dial (or the active test
// override installed through SetDialerForTest).
func DialPort(ctx context.Context, port int, addr string) (net.Conn, error) {
	dialMu.RLock()
	fn := dialFn
	dialMu.RUnlock()
	return fn(ctx, port, addr)
}

// SetDialerForTest replaces the dialer used by DialPort and returns both the previous dialer and a
// restore function.
func SetDialerForTest(fn DialFunc) (prev DialFunc, restore func()) {
	dialMu.Lock()
	prev = dialFn
	if fn != nil {
		dialFn = fn
	} else {
		dialFn = localport.Dial
	}
	dialMu.Unlock()
	return prev, func() {
		dialMu.Lock()
		dialFn = prev
		dialMu.Unlock()
	}
}
