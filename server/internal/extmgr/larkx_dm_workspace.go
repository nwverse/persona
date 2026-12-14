package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

type larkxWorkspaceGrant struct {
	Sender     string `json:"sender_id"`
	Chat       string `json:"chat_id"`
	Profile    string `json:"profile"`
	AutoSend   bool   `json:"auto_send"`
	CodeSearch bool   `json:"code_search"`
	CodeRead   bool   `json:"code_read"`
	LogRead    bool   `json:"log_read"`
	RDSRead    bool   `json:"rds_read"`
	HiveRead   bool   `json:"hive_read"`
	DoradoRead bool   `json:"dorado_read"`
}

func (g larkxWorkspaceGrant) tools() []string {
	var names []string
	for _, tool := range []struct {
		name    string
		enabled bool
	}{
		{guestworkspace.CodeSearch, g.CodeSearch},
		{guestworkspace.CodeRead, g.CodeRead},
		{guestworkspace.LogRead, g.LogRead},
		{guestworkspace.RDSRead, g.RDSRead},
		{guestworkspace.HiveRead, g.HiveRead},
		{guestworkspace.DoradoRead, g.DoradoRead},
	} {
		if tool.enabled {
			names = append(names, tool.name)
		}
	}
	return names
}

const larkxWorkspaceProviderID = "guest-workspace"
const larkxWorkspaceProviderTool = "guestworkspace_query"

func applyLarkxWorkspaceConfig(cfg *larkxDMGuestConfig, provider offeredTool) {
	var saved struct {
		Enabled bool                  `json:"guest_dm_workspace_enabled"`
		Grants  []larkxWorkspaceGrant `json:"guest_dm_workspace_grants"`
		Backend string                `json:"guest_dm_workspace_backend"`
	}
	if json.Unmarshal(provider.ext.Record.Config, &saved) == nil {
		cfg.WorkspaceEnabled, cfg.WorkspaceGrants = saved.Enabled, saved.Grants
		if saved.Backend == assistantwire.WorkspaceBackendGuest || saved.Backend == assistantwire.WorkspaceBackendWorker {
			cfg.WorkspaceBackend = saved.Backend
		}
	}
}

// workspaceBackendForTurn reports the backend selected by the provider config, defaulting to the worker path.
func workspaceBackendForTurn(cfg larkxDMGuestConfig) string {
	if cfg.WorkspaceBackend == assistantwire.WorkspaceBackendGuest {
		return assistantwire.WorkspaceBackendGuest
	}
	return assistantwire.WorkspaceBackendWorker
}

func (s *larkxDMState) workspaceContext(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.workspace == nil {
		s.workspace = make(map[context.Context]context.CancelFunc)
	}
	s.workspace[ctx] = cancel
	s.mu.Unlock()
	return ctx, func() {
		cancel()
		s.mu.Lock()
		delete(s.workspace, ctx)
		s.mu.Unlock()
	}
}

func (s *larkxDMState) cancelWorkspace(id string) {
	if id != larkxDMChannel && id != larkxWorkspaceProviderID {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cancel := range s.workspace {
		cancel()
	}
}

// notifyLarkxWorkspaceRevoked asks the assistant to stop any native guest research session whose live revision no
// longer checks out. It is best effort: every workspace tool call and reply rechecks the revision anyway, and the
// manager's own app-call contexts were cancelled above. The call is made off the registry change path to avoid
// re-entering the registry while its change lock is held.
func (h *Manager) notifyLarkxWorkspaceRevoked() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = h.callAssistant(ctx, assistantwire.MethodLarkxWorkspaceRevoked, assistantwire.LarkxWorkspaceRevoke{}, nil)
}

func (cfg larkxDMGuestConfig) workspaceGrant(sender, chat string) (larkxWorkspaceGrant, bool) {
	if !cfg.Enabled || !cfg.WorkspaceEnabled || cfg.Mode == larkxDMModeOff ||
		!cfg.Senders[sender] || (len(cfg.Chats) > 0 && !cfg.Chats[chat]) || chat == "" {
		return larkxWorkspaceGrant{}, false
	}
	var found larkxWorkspaceGrant
	for _, grant := range cfg.WorkspaceGrants {
		if grant.Sender != sender || grant.Chat != chat {
			continue
		}
		if found.Profile != "" || !guestworkspace.Alias(grant.Profile) || len(grant.tools()) == 0 {
			return larkxWorkspaceGrant{}, false
		}
		found = grant
	}
	return found, found.Profile != ""
}

func (h *Manager) larkxWorkspaceProvider(ctx context.Context) (offeredTool, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return offeredTool{}, false
	}
	if p := h.extensions.reg.Snapshot(larkxWorkspaceProviderID); p == nil || !p.Record.Enabled {
		return offeredTool{}, false
	}
	t, ok := h.offered(ctx, larkxWorkspaceProviderTool, true)
	return t, ok && t.ext.Record.ID == larkxWorkspaceProviderID && t.item.Access == wire.MCPToolAccessRead
}

var errLarkxWorkspaceUnavailable = errors.New("workspace access is unavailable")

func larkxWorkspaceRevision(cfg larkxDMGuestConfig, provider offeredTool) string {
	return cfg.Revision + "/" + provider.ext.Record.UpdatedAt.UTC().Format(time.RFC3339Nano)
}

func (h *Manager) larkxWorkspaceAuthorized(ctx context.Context, req assistantwire.LarkxWorkspaceRequest) (larkxDMGuestConfig, larkxWorkspaceGrant, offeredTool, bool) {
	cfg := h.larkxDMConfig()
	provider, ok := h.larkxWorkspaceProvider(ctx)
	if !ok {
		return cfg, larkxWorkspaceGrant{}, offeredTool{}, false
	}
	applyLarkxWorkspaceConfig(&cfg, provider)
	grant, ok := cfg.workspaceGrant(string(req.SenderID), string(req.ChatID))
	if !ok || req.Revision == "" || req.RequestID == "" {
		return cfg, grant, offeredTool{}, false
	}
	return cfg, grant, provider, larkxWorkspaceRevision(cfg, provider) == req.Revision
}

func (h *Manager) larkxWorkspaceCall(ctx context.Context, req assistantwire.LarkxWorkspaceRequest) (assistantwire.LarkxWorkspaceResponse, error) {
	out := assistantwire.LarkxWorkspaceResponse{}
	cfg, grant, provider, ok := h.larkxWorkspaceAuthorized(ctx, req)
	if !ok {
		return out, errLarkxWorkspaceUnavailable
	}
	if req.Action != "check" {
		var end func()
		ctx, end = h.larkxDMLimits.workspaceContext(ctx)
		defer end()
		// Register first so a later registry change cancels the operation.
		cfg, grant, provider, ok = h.larkxWorkspaceAuthorized(ctx, req)
		if !ok || ctx.Err() != nil {
			return out, errLarkxWorkspaceUnavailable
		}
	}
	switch req.Action {
	case "check":
		return out, nil
	case "research":
		if strings.TrimSpace(req.Text) == "" || len(req.Text) > 8000 || guestworkspace.Restricted(req.Text) {
			return out, errLarkxWorkspaceUnavailable
		}
		args, err := json.Marshal(struct {
			Profile  string   `json:"profile"`
			Tool     string   `json:"tool"`
			Question string   `json:"question"`
			Tools    []string `json:"tools"`
		}{grant.Profile, "research", req.Text, grant.tools()})
		if err != nil {
			return out, errLarkxWorkspaceUnavailable
		}
		cctx, cancel := context.WithTimeout(ctx, guestworkspace.ResearchDuration)
		defer cancel()
		result, err := guestworkspace.ProviderResult(h.callMCPTool(cctx, asker{}, provider, args, false))
		_, _, _, stillAuthorized := h.larkxWorkspaceAuthorized(ctx, req)
		if err != nil || !stillAuthorized || cctx.Err() != nil {
			h.audit(context.Background(), larkxDMChannel, "workspace_research", "", map[string]any{
				"request_id": req.RequestID, "status": "refused",
			})
			return out, errLarkxWorkspaceUnavailable
		}
		h.audit(context.Background(), larkxDMChannel, "workspace_research", "", map[string]any{
			"request_id": req.RequestID, "status": "ok", "bytes": len(result),
		})
		out.Text = result
		return out, nil
	case "send", "auto_send":
		if cfg.Mode != larkxDMModeAuto && cfg.Mode != larkxDMModeConfirm {
			return out, errLarkxWorkspaceUnavailable
		}
		if req.Action == "auto_send" && !grant.AutoSend {
			return out, errLarkxWorkspaceUnavailable
		}
		if strings.TrimSpace(req.Text) == "" || len(req.Text) > 12000 || guestworkspace.Restricted(req.Text) {
			return out, errors.New("workspace answer did not pass review")
		}
		if ctx.Err() != nil {
			return out, errLarkxWorkspaceUnavailable
		}
		_, err := h.channelSendPiece(ctx, larkxDMChannel, channel.SendParams{
			Ref: "larkxdm:" + string(req.RequestID), ReplyTo: string(req.RequestID), Kind: "answer", Text: req.Text,
		}, proto.ToneCardRef{})
		return out, err
	case "read":
		if !slices.Contains(grant.tools(), req.Tool) {
			return out, errLarkxWorkspaceUnavailable
		}
		q, err := guestworkspace.Parse(req.Tool, req.Args)
		if err != nil || q.RequestID != req.RequestID {
			return out, errLarkxWorkspaceUnavailable
		}
		q.RequestID = ""
		args, err := json.Marshal(struct {
			Profile string                            `json:"profile"`
			Tool    string                            `json:"tool"`
			Query   assistantwire.LarkxWorkspaceQuery `json:"query"`
		}{grant.Profile, req.Tool, q})
		if err != nil {
			return out, errLarkxWorkspaceUnavailable
		}
		readCtx, cancel := context.WithTimeout(ctx, workspaceReadDuration(req.Tool))
		defer cancel()
		start := time.Now()
		result := h.callMCPTool(readCtx, asker{}, provider, args, false)
		content, reviewErr := guestworkspace.ProviderResult(result)
		status := "ok"
		if reviewErr != nil {
			status = "provider_refused"
		}
		if _, _, _, stillAuthorized := h.larkxWorkspaceAuthorized(ctx, req); !stillAuthorized || readCtx.Err() != nil {
			status = "expired_or_revoked"
		}
		h.audit(context.Background(), larkxDMChannel, "workspace_read", "", map[string]any{
			"request_id": req.RequestID, "tool": req.Tool, "resource": q.Resource, "status": status,
			"bytes": len(content), "elapsed_ms": time.Since(start).Milliseconds(),
		})
		if status != "ok" {
			return out, errLarkxWorkspaceUnavailable
		}
		out.Text = content
		return out, nil
	default:
		return out, errLarkxWorkspaceUnavailable
	}
}

func workspaceReadDuration(tool string) time.Duration {
	switch tool {
	case guestworkspace.CodeSearch, guestworkspace.CodeRead:
		return 5 * time.Second
	case guestworkspace.RDSRead:
		return 8 * time.Second
	case guestworkspace.LogRead:
		return 12 * time.Second
	default:
		return 10 * time.Second
	}
}
