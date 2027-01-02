package companions

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Run is copied from the host after the listener and named pipe have been installed.
type Run struct {
	runners               Runners
	life                  context.Context
	path, dial            string
	check                 chan<- struct{}
	pipe, discovery, auto bool
	release               func() bool
}

func NewRun(life context.Context, path, pipe string, discovery, auto bool, check chan<- struct{}, release func() bool, runners Runners) Run {
	if life == nil {
		life = context.Background()
	}
	r := Run{runners: runners, life: life, path: path, dial: path, check: check, pipe: pipe != "", discovery: discovery, auto: auto, release: release}
	if pipe != "" {
		r.dial = pipe
	}
	return r
}

const (
	companionHelloGrace  = 5 * time.Second
	companionCheckWindow = 250 * time.Millisecond
)

type socketChecks struct {
	mu   sync.Mutex
	last time.Time
}

type companionHello struct {
	received bool
	stop     func()
}

func (h *companionHello) receive() {
	h.received = true
	if h.stop != nil {
		h.stop()
		h.stop = nil
	}
}

func (h *companionHello) watch(ctx context.Context, r Run, checks *socketChecks, exited <-chan struct{}) func() {
	if h.received || r.check == nil || runtime.GOOS == "windows" || r.pipe {
		return func() {}
	}
	wait, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(companionHelloGrace, func() {
		checks.mu.Lock()
		defer checks.mu.Unlock()
		if wait.Err() != nil || r.life.Err() != nil || time.Since(checks.last) < companionCheckWindow {
			return
		}
		select {
		case <-exited:
			return
		default:
		}
		checks.last = time.Now()
		select {
		case r.check <- struct{}{}:
		default:
		}
	})
	h.stop = func() { cancel(); timer.Stop() }
	return h.stop
}

// Each bridge owns one lifecycle. Stop holds lifecycleMu across the join but
// releases mu so the exiting instance can finish its last observation.
type lifecycle struct {
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	wakeCh      chan struct{}
	instance    string
	pid         int
	hello       companionHello
	takeover    sync.Mutex
	yieldGrace  time.Duration
	seq         atomic.Uint64
}

func (b *lifecycle) startLocked(run Run) (context.Context, chan struct{}, chan struct{}) {
	ctx, cancel := context.WithCancel(run.life)
	b.cancel, b.done, b.wakeCh = cancel, make(chan struct{}), make(chan struct{}, 1)
	return ctx, b.done, b.wakeCh
}

func (b *lifecycle) stopLocked() {
	b.cancel()
	b.cancel, b.wakeCh = nil, nil
	done := b.done
	b.mu.Unlock()
	<-done
	b.mu.Lock()
	b.done = nil
}

func (b *lifecycle) current() (string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.instance, b.pid
}

func (b *lifecycle) begin(instance string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.instance, b.pid, b.hello = instance, 0, companionHello{}
}

func (b *lifecycle) end(instance string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.instance == instance {
		b.instance, b.pid, b.hello = "", 0, companionHello{}
	}
}

func (b *lifecycle) connected(instance string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.instance == instance && b.hello.received
}

func (b *lifecycle) note(instance string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if instance != "" && b.instance == instance {
		b.hello.receive()
	}
}

func (b *lifecycle) wake() {
	b.mu.Lock()
	ch := b.wakeCh
	b.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (b *lifecycle) watchHello(ctx context.Context, run Run, checks *socketChecks, exited <-chan struct{}) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hello.watch(ctx, run, checks, exited)
}
