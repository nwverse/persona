package taskworkspace

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
)

// authorizeLead verifies the tool call is the live lead seat of direction before any read or write. A missing
// authority or failed seat check is unauthorized; an unknown direction is not_found.
func (s *okrStore) authorizeLead(ctx context.Context, call modapi.ToolCall, direction string) error {
	if strings.TrimSpace(direction) == "" {
		return okrInvalid("direction_id is required")
	}
	if s.lead == nil {
		return okrUnauthorizedf("no authoritative direction seat is available")
	}
	if _, err := s.lead.AuthorizeDirectionLead(ctx, call, modapi.WorkspaceDirectionID(direction)); err != nil {
		switch {
		case errors.Is(err, modapi.ErrWorkspaceLeadUnauthorized):
			return okrUnauthorizedf("%v", err)
		case isDirectionNotFound(err):
			return okrNotFoundf("%v", err)
		default:
			return okrFail(okrCodeUnavailable, errOKRUnavailable, "authorize direction lead: %v", err)
		}
	}
	return nil
}

func isDirectionNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such direction")
}

func okrTools(store *okrStore, prompts modapi.PromptPort) []modapi.MCPTool {
	return []modapi.MCPTool{
		workspaceTool(prompts, "workspace_okr_get", func(ctx context.Context, call modapi.ToolCall, _ string, in okrGetInput) (modapi.ToolResult, error) {
			if err := store.authorizeLead(ctx, call, in.DirectionID); err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.getOKR(ctx, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_okr_save", func(ctx context.Context, call modapi.ToolCall, _ string, in okrSaveInput) (modapi.ToolResult, error) {
			if err := store.authorizeLead(ctx, call, in.DirectionID); err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.saveOKR(ctx, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_okr_note", func(ctx context.Context, call modapi.ToolCall, _ string, in okrNoteInput) (modapi.ToolResult, error) {
			if err := store.authorizeLead(ctx, call, in.DirectionID); err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.appendNote(ctx, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_metrics_save", func(ctx context.Context, call modapi.ToolCall, _ string, in metricsSaveInput) (modapi.ToolResult, error) {
			if err := store.authorizeLead(ctx, call, in.DirectionID); err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.saveMetrics(ctx, in)
			return toolWorkspaceResult(out, err)
		}),
		workspaceTool(prompts, "workspace_metrics_record", func(ctx context.Context, call modapi.ToolCall, _ string, in metricRecordInput) (modapi.ToolResult, error) {
			if err := store.authorizeLead(ctx, call, in.DirectionID); err != nil {
				return modapi.ToolResult{}, err
			}
			out, err := store.recordPoint(ctx, in)
			return toolWorkspaceResult(out, err)
		}),
	}
}
