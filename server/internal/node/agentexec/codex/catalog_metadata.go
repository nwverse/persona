package codex

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// Both external and Persona-owned app-servers advertise the same model metadata.
// The parsing and typed model/list payload live in agentexec/codex; this adapter
// maps the shared typed result onto the connection's unexported model record.
func ModelCatalog(ctx context.Context, call func(context.Context, string, any, any) error) (map[string]agentexec.CodexModelEfforts, error) {
	parsed, err := ReadModels(ctx, call)
	if err != nil {
		return nil, err
	}
	models := make(map[string]agentexec.CodexModelEfforts, len(parsed))
	for id, m := range parsed {
		models[id] = agentexec.CodexModelEfforts{Levels: m.Levels(), Def: m.Default(), Tiers: m.Tiers()}
	}
	return models, nil
}

func EffortsOf(m agentexec.CodexModelEfforts) ModelEfforts {
	return NewModelEfforts(m.Levels, m.Def, m.Tiers)
}
