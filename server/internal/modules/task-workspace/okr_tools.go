package taskworkspace

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
)

// authorizeLead verifies the tool call is the live lead seat of direction before any read or write, and returns the
// direction that check read. A missing
// authority or failed seat check is unauthorized; an unknown direction is not_found.
func (s *okrStore) authorizeLead(ctx context.Context, call modapi.ToolCall, direction string) (okrDirection, error) {
	if strings.TrimSpace(direction) == "" {
		return okrDirection{}, okrInvalid("direction_id is required")
	}
	if s.lead == nil {
		return okrDirection{}, okrUnauthorizedf("no authoritative direction seat is available")
	}
	view, err := s.lead.AuthorizeDirectionLead(ctx, call, modapi.WorkspaceDirectionID(direction))
	if err != nil {
		switch {
		case errors.Is(err, modapi.ErrWorkspaceLeadUnauthorized):
			return okrDirection{}, okrUnauthorizedf("%v", err)
		case isDirectionNotFound(err):
			return okrDirection{}, okrNotFoundf("%v", err)
		default:
			return okrDirection{}, okrFail(okrCodeUnavailable, errOKRUnavailable, "authorize direction lead: %v", err)
		}
	}
	return okrDirectionOf(view)
}

func isDirectionNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such direction")
}

func okrTools(store *okrStore, prompts modapi.PromptPort) []modapi.MCPTool {
	return []modapi.MCPTool{
		workspaceTool(prompts, "workspace_okr_get", func(ctx context.Context, call modapi.ToolCall, _ string, in okrGetInput) (modapi.ToolResult, error) {
			direction, err := store.authorizeLead(ctx, call, in.DirectionID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.getOKR(ctx, direction, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_okr_save", func(ctx context.Context, call modapi.ToolCall, _ string, in okrSaveInput) (modapi.ToolResult, error) {
			direction, err := store.authorizeLead(ctx, call, in.DirectionID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.saveOKR(ctx, direction, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_okr_note", func(ctx context.Context, call modapi.ToolCall, _ string, in okrNoteInput) (modapi.ToolResult, error) {
			direction, err := store.authorizeLead(ctx, call, in.DirectionID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.appendNote(ctx, direction, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_metrics_save", func(ctx context.Context, call modapi.ToolCall, _ string, in metricsSaveInput) (modapi.ToolResult, error) {
			direction, err := store.authorizeLead(ctx, call, in.DirectionID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.saveMetrics(ctx, direction, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_metrics_record", func(ctx context.Context, call modapi.ToolCall, _ string, in metricRecordInput) (modapi.ToolResult, error) {
			direction, err := store.authorizeLead(ctx, call, in.DirectionID)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.recordPoint(ctx, direction, in)
			return toolWorkspaceResult(out, err)
		}),
	}
}
