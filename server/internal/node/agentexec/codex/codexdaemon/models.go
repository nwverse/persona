package codexdaemon

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexEffortThread is the app-server thread of a Codex session the phone drives through the protocol (sendCodex): a
// session an app-server lists (joined when the phone first writes to it) or a herdr pane already joined. Not a pane on
// the terminal route (its messages are typed), not a subagent (its parent drives it).
func (n *Registry) EffortThread(id string) (*Remote, Thread, bool) {
	return n.EffortThreadCtx(context.Background(), id)
}

func (n *Registry) EffortThreadCtx(ctx context.Context, id string) (*Remote, Thread, bool) {
	c, t, err := n.OwnerCtx(ctx, id)
	if err != nil || t.parent != "" {
		return nil, Thread{}, false
	}
	if route, ok := sessionexec.RouteFrom(ctx); !ok || route.Kind != proto.SessionRouteAppServer {
		if a, live := n.panes.View().AgentOK(id); live && a.Agent == "codex" && !t.joined {
			return nil, Thread{}, false
		}
	}
	return c, t, true
}

func (c *Remote) Efforts(model string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if model == "" {
		return codex.EffortLevels
	}
	return codex.EffortsOf(c.models[model]).Choices()
}

// loadModels reads model/list once per connection (hidden models too: a thread may run one) for the efforts each model
// takes. Best effort: without it every thread offers codexEffortLevels.
func (c *Remote) loadModels() {
	ctx, cancel := context.WithTimeout(c.ctx, 20*time.Second)
	defer cancel()
	models, err := codex.ModelCatalog(ctx, c.wire.Call)
	if err != nil {
		c.pool.logf("codex %s: model/list: %v; threads offer every effort level", c.spec.ID, err)
		return
	}
	c.mu.Lock()
	c.models = models
	c.mu.Unlock()
	c.pool.Notify()
}

// The configured value never includes a pick still waiting for a Persona turn.
func (n *Registry) ModelNow(id string, c *Remote, t Thread, rollout string) string {
	return cmp.Or(t.model, rollout)
}

func (n *Registry) EffortNow(id string, c *Remote, t Thread, rollout string) string {
	if t.model == "" {
		return cmp.Or(t.effort, rollout)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmp.Or(t.effort, rollout, c.models[t.model].Def)
}
