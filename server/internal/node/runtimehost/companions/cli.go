package companions

import (
	"context"
	"errors"
	"os/exec"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
)

// Kiro and OpenCode use the same light supervisor. Each owns its own launch
// generation, discovery, command and runtime-name policy.
type cliBridge struct {
	lifecycle
	*resources
	id, name, label, binary, external, prefix, disabled string
	match                                               func(runtimewire.Hello) bool
	findBin                                             func() string
	command                                             func(context.Context, Run, string, string) (*exec.Cmd, error)
	opts                                                []light.CompanionOption
}

func (b *cliBridge) enable(on bool) {
	run := b.local.CompanionRun()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if on == (b.cancel != nil) {
		return
	}
	if !on {
		b.stopLocked()
		return
	}
	ctx, done, wake := b.startLocked(run)
	sup := b.supervisor(run)
	go func() { defer close(done); sup.Loop(ctx, wake) }()
}

func (b *cliBridge) peers(instance string) selection {
	var s selection
	for _, p := range b.dir.Candidates() {
		hello := p.Hello()
		if p.Daemon() || !b.match(hello) {
			continue
		}
		if hello.Runtime == b.id && instance != "" && hello.Instance == instance {
			s.consider(p)
		} else {
			s.external = true
		}
	}
	return s
}

func (b *cliBridge) admit(ctx context.Context, in runtimeowner.CandidateView, a *Admission) error {
	hello := in.Hello()
	if in.Daemon() || !b.match(hello) {
		return nil
	}
	named := hello.Runtime == b.id
	instance, _ := b.current()
	if instance != "" && !(named && hello.Instance == instance) {
		return a.takeOver(ctx, b.name, &b.lifecycle, b.peers, instance, named, false)
	}
	if named && instance != "" {
		a.confirm(&b.lifecycle, instance)
	}
	return nil
}

func (b *cliBridge) left(in runtimeowner.CandidateView) bool {
	if in.Daemon() || !b.match(in.Hello()) {
		return false
	}
	b.wake()
	return true
}

func (b *cliBridge) supervisor(run Run) *light.CompanionSupervisor {
	opts := []light.CompanionOption{
		light.WithCompanionIdentity(b.label, b.binary, b.external, b.prefix, b.disabled, run.path),
		light.WithCompanionSequence(&b.seq),
		light.WithCompanionFindBin(b.findBin),
		light.WithCompanionCommand(func(ctx context.Context, bin, instance string) (*exec.Cmd, error) {
			return b.command(ctx, run, bin, instance)
		}),
		light.WithCompanionPeers(func() bool { return b.peers("").external }, func(instance string) (bool, func()) {
			peers := b.peers(instance)
			if !peers.external {
				return false, nil
			}
			builtin := peers.builtin.Conn()
			if builtin == nil {
				return true, nil
			}
			return true, func() { builtin.End(errors.New(b.label + " yielded to external runtime")) }
		}),
		light.WithCompanionHelloHooks(b.begin, b.end, b.connected, func(ctx context.Context) func() {
			return b.watchHello(ctx, run, &b.checks, nil)
		}),
		light.WithCompanionLogger(b.logger.Printf),
	}
	return light.NewCompanionSupervisor(append(opts, b.opts...)...)
}

func (b *cliBridge) joined(in runtimeowner.CandidateView) { b.left(in) }
