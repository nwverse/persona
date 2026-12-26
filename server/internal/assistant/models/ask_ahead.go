package models

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// askAhead asks for several launchers' models at once, for a check of a Start card, and for the computer's launchers ("")
// with them: one after the other, a slow computer would take its time for each. ask waits for its answer, and whoever
// needs it next finds it kept (platform.Questions). Outside a check nothing is asked ahead.
func (c *Component) askAhead(ctx context.Context, launchers []string, ask func(launcher string)) {
	if !platform.InCheck(ctx) || len(launchers) < 2 {
		return
	}
	var asked sync.WaitGroup
	for _, name := range launchers {
		asked.Go(func() {
			var err error
			defer func() {
				if err != nil {
					c.host.Logf("models: asking for %s's ahead: %v", name, err)
				}
			}()
			defer rpc.CatchHandlerPanic("asking for models ahead", &err)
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
// manages, and the launchers of its tasks' computers ("": of any, for a task without one). It holds no value that may be
// shown: it is only hashed.
func (c *Component) CardRevision(ctx context.Context, machines []string) []any {
	profiles, _, _ := c.ReadModelProfiles(ctx)
	state, _ := c.ReadModelProfileState(ctx)
	launchers := make([]string, len(machines))
	for i, machine := range machines {
		launchers[i] = c.launchersRevision(machine)
	}
	return []any{profiles, state.Active, c.StoredLaunchers(ctx), launchers}
}

// asOfNow is ctx for a question about machine's launchers or models.
func (c *Component) asOfNow(ctx context.Context, machine string) context.Context {
	return platform.AsOf(ctx, func() string { return c.launchersRevision(machine) })
}

// launchersRevision changes when what is kept of machine's launchers or models is dropped. A check's question about them
// is asked as of it (platform.AsOf): an answer from before does not come back as a new one.
func (c *Component) launchersRevision(machine string) string {
	if machine != "" {
		machine = cmp.Or(c.host.Canonical(machine), machine)
	}
	c.models.CacheMu.Lock()
	defer c.models.CacheMu.Unlock()
	return fmt.Sprint(c.models.LauncherLists.Generation(machine), " ", c.models.modelRowsChanged.UnixNano())
}
