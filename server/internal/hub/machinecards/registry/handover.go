package registry

import (
	"bytes"
	"sync"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// ConnectionHost is the manager-bus boundary needed for ordered config hand-over.
type ConnectionHost[C comparable] interface {
	CurrentConnection(manager string) C
	ConnectionPeerReady(c C) bool
	HelloPending(c C) bool
	ClearHelloPending(c C)
	SendConfig(c C, raw []byte) error
	Logf(format string, args ...any)
}

// pushLock returns the per-manager send mutex, creating it under the state lock.
func (s *service[M, C]) pushLock(id string) *sync.Mutex {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pushMu == nil {
		d.pushMu = map[string]*sync.Mutex{}
	}
	mu := d.pushMu[id]
	if mu == nil {
		mu = &sync.Mutex{}
		d.pushMu[id] = mu
	}
	return mu
}

// PushDevicesConfigFor sends one config only to the current connection, and records
// the sent snapshot only after a successful send to that same valid connection.
func (s *service[M, C]) PushDevicesConfigFor(id string, force bool) {
	mu := s.pushLock(id)
	mu.Lock()
	defer mu.Unlock()
	h := s.host.(ConnectionHost[C])
	c := h.CurrentConnection(id)
	var zero C
	if c == zero || !h.ConnectionPeerReady(c) || h.HelloPending(c) {
		return
	}
	raw := marshalConfig(s.ConfigForManager(id))
	if h.CurrentConnection(id) != c || h.HelloPending(c) {
		return
	}
	d := &s.devices
	d.mu.Lock()
	if force {
		delete(d.sent, id)
	}
	same := !force && d.sentConn[id] == c && bytes.Equal(raw, d.sent[id])
	d.mu.Unlock()
	if same {
		return
	}
	if err := h.SendConfig(c, raw); err != nil {
		return
	}
	if h.CurrentConnection(id) != c {
		return
	}
	d.mu.Lock()
	if d.sent == nil {
		d.sent = map[string][]byte{}
	}
	if d.sentConn == nil {
		d.sentConn = map[string]C{}
	}
	d.sent[id] = raw
	d.sentConn[id] = c
	d.mu.Unlock()
}

// DevicesHelloForConn serializes hello with ordinary pushes and records the config
// for the specified connection only if it is still current after generation.
func (s *service[M, C]) DevicesHelloForConn(id string, c C, clearPending bool) *devicewire.Config {
	mu := s.pushLock(id)
	mu.Lock()
	defer mu.Unlock()
	h := s.host.(ConnectionHost[C])
	var zero C
	cfg := s.ConfigForManager(id)
	raw := marshalConfig(cfg)
	if c != zero {
		if clearPending {
			h.ClearHelloPending(c)
		}
		if h.CurrentConnection(id) != c {
			return &cfg
		}
	}
	d := &s.devices
	d.mu.Lock()
	if d.sent == nil {
		d.sent = map[string][]byte{}
	}
	if d.sentConn == nil {
		d.sentConn = map[string]C{}
	}
	d.sent[id] = raw
	d.sentConn[id] = c
	d.mu.Unlock()
	return &cfg
}

// ForgetDevicesSentConn clears only the matching connection's snapshot owner.
func (s *service[M, C]) ForgetDevicesSentConn(c C, manager string) {
	var zero C
	if c == zero || manager == "" {
		return
	}
	d := &s.devices
	d.mu.Lock()
	if d.sentConn[manager] == c {
		delete(d.sentConn, manager)
	}
	d.mu.Unlock()
}

func marshalConfig(cfg devicewire.Config) []byte {
	raw, _ := jsonMarshal(cfg)
	return raw
}
