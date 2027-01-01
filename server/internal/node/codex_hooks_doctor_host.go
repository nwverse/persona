package node

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

type codexHookRemote struct{ remote *codexdaemon.Remote }

func (r codexHookRemote) Home() string { return r.remote.Spec().Home }

func (r codexHookRemote) Trust(ctx context.Context) ([]codexhooks.HooksListEntry, error) {
	return r.remote.CodexHooksTrust(ctx, doctor.DoctorDialTimeout)
}

type codexHookSource struct{ n *Node }

func (s codexHookSource) Homes() []string {
	homes := s.n.codexPool.Inventory().Homes
	if r := s.n.codexPool; r != nil {

		for _, remote := range r.Remotes() {
			if !slices.Contains(homes, remote.Spec().Home) {
				homes = append(homes, remote.Spec().Home)
			}
		}
	}
	return homes
}

func (s codexHookSource) Remotes() []doctor.HomeRemote {
	if s.n.codexPool == nil {
		return nil
	}
	remotes := s.n.codexPool.Remotes()
	out := make([]doctor.HomeRemote, 0, len(remotes))
	for _, remote := range remotes {
		out = append(out, codexHookRemote{remote: remote})
	}
	return out
}

func (s codexHookSource) DefaultHome() string { return s.n.codexHome() }

func (s codexHookSource) Probe(home string, deadline time.Time, read func() []string) ([]string, bool) {
	return codexHookHomes.Probe(home, deadline, read)
}

func (n *Node) fixCodexHooks(_ context.Context) (bool, error) {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" {
		return false, nil
	}
	source := codexHookSource{n: n}
	homes := source.Homes()
	if len(homes) == 0 {
		home := n.codexHome()
		if st, err := os.Stat(home); err != nil || !st.IsDir() {
			return false, nil
		}
		homes = []string{home}
	}
	return doctor.FixHooks(homes, n.home, n.dir, n.bin, source.Probe)
}

func codexHooksCheckFromNode(sock, home string) func(context.Context, i18n.Lang) (doctor.Check, bool) {
	source := codexHookSource{n: &Node{home: home}}
	return doctor.CodexHooksCheckFromNode(sock, home, source)
}

func codexHooksFixFor(home, dir, bin string) func(context.Context) (bool, error) {
	return func(_ context.Context) (bool, error) {
		source := codexHookSource{n: &Node{home: home, dir: dir, bin: bin}}
		homes := source.Homes()
		if len(homes) == 0 {
			if st, err := os.Stat(source.DefaultHome()); err != nil || !st.IsDir() {
				return false, nil
			}
			homes = []string{source.DefaultHome()}
		}
		return doctor.FixHooks(homes, home, dir, bin, source.Probe)
	}
}
