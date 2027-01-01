package companions

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/rpc"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// A local account requires the socket user's PID, current package and exact
// account directory. Compatibility with an unknown child PID grants no such trust.
func (b *agyBridge) localAccount(in runtimeowner.CandidateView) bool {
	h, at := in.Hello(), in.Identity()
	if in.Daemon() || h.Runtime != agyRuntimeID || h.Caps.RemoteAgent || !filepath.IsAbs(h.DataDir) || at.PID() <= 0 || !at.SameUser() {
		return false
	}
	if hash := PackageHash(); hash == "" || h.CompanionHash != hash {
		return false
	}
	return localpath.SameDir(h.DataDir, usagemeterlocal.AgyDataRoot(b.local.CompanionHome()))
}

func (b *agyBridge) outdated(hash string) bool {
	current := PackageHash()
	if !runtimeextras.IsOutdatedExternalAgy(hash, current) {
		return false
	}
	b.logger.Printf("agy runtime: preempting outdated external companion (hash %s) with builtin %s", hash, current)
	return true
}

func (b *agyBridge) admit(ctx context.Context, in runtimeowner.CandidateView, a *Admission) error {
	h, hello := in.Conn(), in.Hello()
	if in.Daemon() || hello.Runtime != agyRuntimeID {
		return nil
	}
	instance, pid := b.current()
	builtin := instance != "" && hello.Instance == instance && h.StartedAs(pid)
	a.claim.AgyOrigin(builtin, !builtin && b.localAccount(in))
	if builtin {
		var old []runtimeowner.CandidateView
		for _, p := range b.dir.Candidates() {
			was := p.Hello()
			if was.Runtime == agyRuntimeID && !p.Daemon() && was.Instance != instance && b.outdated(was.CompanionHash) {
				old = append(old, p)
			}
		}
		a.claim.Replace(old...)
		a.confirm(&b.lifecycle, instance)
		return nil
	}
	if b.local.CompanionRun().auto || instance != "" {
		if hash := PackageHash(); runtimeextras.IsOutdatedExternalAgy(hello.CompanionHash, hash) {
			if hello.Package != nil && runtimeextras.CanSelfUpdateExternalAgy(hello.Package.Name, hello.Package.Hash, hash, agyPackage) && b.dir.GrantUpdateOnly(h, hello) {
				runtimeextras.LogRuntime(b.logger.Printf, "update_only_accept", hello.Runtime, h.Serial(), hello.CompanionHash, nil)
				a.updateOnly = true
				return nil
			}
			runtimeextras.LogRuntime(b.logger.Printf, "preempt_outdated", hello.Runtime, h.Serial(), hello.CompanionHash, nil)
			return &rpc.Error{Code: "runtime_conflict", Message: "outdated external agy companion; builtin takes precedence"}
		}
	}
	if instance != "" && hello.Instance != instance {
		return a.takeOver(ctx, "agy", &b.lifecycle, b.peers, instance, true, false)
	}
	return nil
}

func (b *agyBridge) left(in runtimeowner.CandidateView) bool {
	if in.Hello().Runtime != agyRuntimeID {
		return false
	}
	b.wake()
	return true
}

func (b *agyBridge) peers(instance string) selection {
	for {
		var s selection
		retry := false
		for _, p := range b.dir.Candidates() {
			h := p.Hello()
			switch {
			case h.Runtime != agyRuntimeID:
				continue
			case instance != "" && h.Instance == instance:
				s.consider(p)
			case !p.Daemon() && b.outdated(h.CompanionHash):
				if b.dir.RetireOutdated(p) {
					p.Conn().End(errors.New("outdated external agy companion"))
				} else {
					retry = true
				}
			default:
				s.external = true
			}
		}
		if !retry {
			return s
		}
	}
}

func (b *agyBridge) agyPeers(instance string) (*runtimeowner.Conn, bool) {
	s := b.peers(instance)
	return s.builtin.Conn(), s.external
}

func (b *agyBridge) joined(in runtimeowner.CandidateView) {
	b.left(in)
	hello := in.Hello()
	if !in.Daemon() && !hello.Caps.RemoteAgent && hello.DataDir != "" && in.Conn().Agent() == agyRuntimeID {
		b.local.RememberAgyRoot(hello.DataDir)
	}
}
