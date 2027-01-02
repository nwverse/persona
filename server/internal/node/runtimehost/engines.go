package runtimehost

import (
	"context"
	"log"
	"os/exec"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
)

// bridgeContext returns the cancellable context a bridge loop runs under,
// defaulting to background for a white-box host without a host context.
func (rh *Host) bridgeContext() (context.Context, context.CancelFunc) {
	base := rh.ctx
	if base == nil {
		base = context.Background()
	}
	return context.WithCancel(base)
}

// A start cannot overtake a stop while the old process is draining. The
// finishing goroutine can still acquire mu to publish its final state.
type lifecycle struct {
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
}

func (b *lifecycle) stop(logger *log.Logger, name, reason string) {
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	if b.cancel == nil {
		b.mu.Unlock()
		return
	}
	b.cancel()
	b.cancel = nil
	done := b.done
	b.mu.Unlock()
	<-done
	if reason != "" && logger != nil {
		logger.Printf("%s bridge: stopped (%s)", name, reason)
	}
}

func (b *lifecycle) stopped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		return false
	}
	if b.done == nil {
		return true
	}
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// EnginesStopped reports whether all supervised engine loops have exited.
func (rh *Host) EnginesStopped() bool {
	stopped := true
	rh.bridges.Range(func(e *bridgehub.Entry) bool {
		if b, ok := e.State().(supervisedEngine); ok {
			stopped = b.stopped()
		}
		return stopped
	})
	return stopped
}

// Programs resolves the engine programs and their local launch settings.
type Programs interface {
	Paseo(context.Context, PaseoLaunch) (*exec.Cmd, error)
	Orca() (*orcahost.Runtime, string, time.Duration, time.Duration)
	CindyBin() string
}

type supervisedEngine interface{ stopped() bool }

// A missing or mismatched registration is an assembly error.
func bridgeState[T any](rh *Host, id string) *T {
	return rh.bridges.MustResolve(bridgehub.LocalKey(id)).State().(*T)
}
