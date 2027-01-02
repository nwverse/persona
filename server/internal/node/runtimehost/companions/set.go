package companions

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
)

type bridge interface {
	enable(bool)
	admit(context.Context, runtimeowner.CandidateView, *Admission) error
	joined(runtimeowner.CandidateView)
	left(runtimeowner.CandidateView) bool
}

// Set keeps the fixed admission order independent of startup and shutdown.
type Set struct {
	agy            *agyBridge
	desktop        *desktopBridge
	opencode, kiro *cliBridge
	order          [4]bridge
}

// Register binds the same instances used for admission to the host registry.
// Shutdown follows registration order. Admission and automatic startup each
// have their own fixed order.
func Register(reg *bridgehub.Registry, dir *runtimeowner.Directory, cfg Config, local Local, env ProcessEnv, hosting Hosting, opts AgySettings) *Set {
	r := &resources{Config: cfg, dir: dir, local: local, env: env}
	s := &Set{agy: newAgy(r, hosting, opts), desktop: newDesktop(r), opencode: newOpencode(r), kiro: newKiro(r)}
	s.order = [4]bridge{s.agy, s.desktop, s.opencode, s.kiro}
	bind := func(id string, b bridge) {
		reg.MustRegister(bridgehub.NewEntry(bridgehub.LocalKey(id), id, b, b.enable, func(string) { b.enable(false) }))
	}
	bind(desktopID, s.desktop)
	bind(s.kiro.id, s.kiro)
	bind(s.opencode.id, s.opencode)
	bind(agyRuntimeID, s.agy)
	return s
}

func (s *Set) StartAuto() {
	s.agy.enable(true)
	s.opencode.enable(true)
	s.kiro.enable(true)
	s.desktop.enable(true)
}

// Always defer Release on return, even when a later bridge refuses admission.
func (s *Set) Prepare(ctx context.Context, in runtimeowner.CandidateView) (*Admission, error) {
	a := &Admission{set: s, in: in}
	for _, b := range s.order {
		if err := b.admit(ctx, in, a); err != nil || a.updateOnly {
			return a, err
		}
	}
	return a, nil
}

func (a *Admission) Joined() {
	for _, b := range a.set.order {
		b.joined(a.in)
	}
}

func (s *Set) Left(h *runtimeowner.Conn) bool {
	in := h.Candidate()
	any := false
	for _, b := range s.order {
		any = b.left(in) || any
	}
	return any
}

func (s *Set) DesktopStarting() bool {
	return agy.DesktopBridgeStarting(s.desktop.deps(s.desktop.local.CompanionRun()))
}

// QuarantineWake captures the probe action for the connection that just registered.
func (s *Set) QuarantineWake(h *runtimeowner.Conn) func() {
	if h.RunsBuiltinAgy() {
		return s.agy.wake
	}
	return nil
}
