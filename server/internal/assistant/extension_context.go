package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

func (s *Service) fetchExtensionContext(ctx context.Context, method string, params any, keyOf func(assistantwire.ExtensionContextBlock) string) map[string][]prompts.ExtensionContext {
	var res assistantwire.ExtensionContextResult
	if s.visitorTodo(ctx, "") != "" || s.appCall(ctx, AppPlugins, method, params, &res) != nil {
		return map[string][]prompts.ExtensionContext{}
	}
	return convpins.GroupExtensionBlocks(res.Blocks, keyOf, oneLine)
}

func (s *Service) projectExtensionContext(ctx context.Context, slugs []string) map[string][]prompts.ExtensionContext {
	if len(slugs) == 0 {
		return map[string][]prompts.ExtensionContext{}
	}
	return s.fetchExtensionContext(ctx, PluginsProjectContext, assistantwire.ProjectContextParams{Projects: slugs}, func(b assistantwire.ExtensionContextBlock) string { return b.Project })
}

func (s *Service) directionExtensionContext(ctx context.Context, ids []string) map[string][]prompts.ExtensionContext {
	if len(ids) == 0 {
		return map[string][]prompts.ExtensionContext{}
	}
	return s.fetchExtensionContext(ctx, PluginsDirectionContext, assistantwire.DirectionContextParams{Directions: ids}, func(b assistantwire.ExtensionContextBlock) string { return b.Direction })
}
