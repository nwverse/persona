package models

import (
	"context"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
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
		asked.Go(func() { ask(name) })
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
	c.models.CacheMu.Lock()
	rows := c.models.modelRowsChanged
	c.models.CacheMu.Unlock()
	return []any{profiles, state.Active, c.StoredLaunchers(ctx), c.models.LauncherLists.Generation(), rows}
}
