package models

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// askAhead asks for several launchers' models at once, for a check of a Start card: one after the other, a slow computer
// would take its time for each. ask waits for its answer, and whoever needs it next finds it kept (platform.Questions).
// Outside a check nothing is asked ahead.
func askAhead(ctx context.Context, launchers []string, ask func(launcher string)) {
	if !platform.InCheck(ctx) || len(launchers) < 2 {
		return
	}
	var asked sync.WaitGroup
	for _, name := range launchers {
		asked.Go(func() {
			defer rpc.CatchHandlerPanic("models of "+name, new(error))
			ask(name)
		})
	}
	asked.Wait()
}

// tierLaunchers are the launchers whose models a tier's candidates are looked up in.
func tierLaunchers(list []TierCandidate) []string {
	var out []string
	for _, c := range list {
		if strings.TrimSpace(c.Model) != "" && !proto.IsExternalLauncher(c.Launcher) {
			out = execAdd(out, c.Launcher)
		}
	}
	return out
}

func withModelHost(ctx context.Context, host string) context.Context {
	if host == "" {
		return ctx
	}
	return context.WithValue(ctx, LauncherModelHostKey{}, host)
}

// CardRevision changes with what a Start card's launchers and models are picked by: the profiles, the providers Persona
// manages, and any computer's own launchers. It holds no value that may be shown: it is only hashed.
func (c *Component) CardRevision(ctx context.Context) []any {
	profiles, _, _ := c.ReadModelProfiles(ctx)
	state, _ := c.ReadModelProfileState(ctx)
	return []any{profiles, state.Active, c.StoredLaunchers(ctx), c.launchersRevision()}
}

// launchersRevision changes when what is kept of the computers' launchers or models is dropped. A check's question about
// them is asked as of it (platform.AsOf): an answer from before does not come back as a new one.
func (c *Component) launchersRevision() string {
	c.models.CacheMu.Lock()
	defer c.models.CacheMu.Unlock()
	return fmt.Sprint(c.models.LauncherLists.Generation(), " ", c.models.modelRowsChanged.UnixNano())
}
