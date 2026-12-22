package schedule

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// workoutSessionMatchesBinding reports whether an existing Health conversation already carries a saved model pick
// matching the workout report's explicitly configured model binding. When it does not (for example, an ongoing Health
// chat started on the main conversation's model before health.workout was configured), continuing in that chat would
// silently route the analysis through the main conversation's model instead of health.workout (#38845).
func (c *Component) workoutSessionMatchesBinding(ctx context.Context, machine, sid string, b assistantwire.ModelBinding) bool {
	pick, ok := c.host.Models().ModelPickOf(ctx, machine, sid)
	if !ok {
		return false
	}
	wantLauncher := strings.TrimPrefix(b.Provider, "launcher.")
	if wantLauncher != "" && pick.Launcher != wantLauncher {
		return false
	}
	wantModel, wantEffort := b.Model, b.Effort
	if match, err := c.host.Models().ResolvePickedModelEffort(ctx, machine, wantLauncher, wantModel, wantEffort); err == nil && match.Folded {
		wantModel, wantEffort = match.ConcreteModel, ""
	}
	if wantModel != "" && wantModel != "default" && pick.Model != wantModel {
		return false
	}
	if wantEffort != "" && pick.Effort != wantEffort {
		return false
	}
	return true
}
