package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) getDispatchMode(ctx context.Context) (string, error) {
	var raw json.RawMessage
	if st := s.store(); st != nil {
		found, err := st.Setting(ctx, settings.DispatchModeKey, &raw)
		if err != nil {
			return "", err
		}
		if found {
			return string(raw), nil
		}
	}
	return `{"mode":"off"}`, nil
}

func (s *Service) setDispatchMode(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	cfg, err := dc.Parse(raw)
	if err != nil {
		return nil, err
	}
	if cfg.Mode == "live" {
		return nil, errors.New("live dispatch is not available on this hub")
	}
	before, err := s.getDispatchMode(ctx)
	if err != nil {
		return nil, err
	}
	after, _ := json.Marshal(cfg)
	if before == string(after) {
		return &ownChange{summary: "Dispatch policy unchanged"}, nil
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_dispatch_mode", i18n.Args{"before": before, "after": string(after)})
		},
		preview: &settingChangePreview{before: before, after: string(after)},
		apply: func(ctx context.Context) (string, error) {
			now, err := s.getDispatchMode(ctx)
			if err != nil || now != before || s.store() == nil {
				return "", errors.New("dispatch settings changed or unavailable")
			}
			if err := s.store().PutSetting(ctx, settings.DispatchModeKey, json.RawMessage(after)); err != nil {
				return "", err
			}
			return "Dispatch settings saved for future decisions", nil
		},
	}, nil
}

func dispatchKind(p *TaskPlan, t *PlanTask) string {
	if p == nil || p.State != planStarted || p.ID == "" || p.ID != t.planID || t.planIndex < 0 || t.planIndex >= len(p.Tasks) {
		return "unknown"
	}
	saved := p.Tasks[t.planIndex]
	if t.TodoID == "" || saved.TodoID != t.TodoID || saved.TaskType != t.TaskType {
		return "unknown"
	}
	switch saved.TaskType {
	case "architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose":
		return saved.TaskType
	}
	return "unknown"
}

func (s *Service) dispatchAdvice(ctx context.Context, c dc.Config, q dc.Snapshot) ([]byte, error) {
	slot, ok := extmgr.BindInstallation(ctx, s.ext, c.Provider)
	if !ok {
		return nil, dc.ErrRejected
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	result := slot.CallReadTool(ctx, "", "", "dispatchpolicy_decide", raw, true)
	if ctx.Err() != nil || result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" || !slot.Current(ctx) {
		return nil, dc.ErrRejected
	}
	return []byte(result.Content[0].Text), nil
}

func (s *Service) dispatchSnapshot(ctx context.Context, t *PlanTask, c dc.Config) (dc.Snapshot, error) {
	p, err := s.loadPlan(ctx, t.planID)
	if err != nil {
		return dc.Snapshot{}, err
	}
	kind := dispatchKind(p, t)
	material, err := visual.ReadDecisionSnapshot(ctx, s.store(), t.TodoID)
	if err != nil || material.Todo() == nil || material.Todo().DoneAt != nil || material.Revision() == "" || len(c.Projects) > 0 && !slices.Contains(c.Projects, material.Todo().Project) {
		return dc.Snapshot{}, dc.ErrRejected
	}
	run, err := s.readTodoRun(ctx, t.TodoID)
	if err != nil || run == nil || t.run == nil || *run != *t.run {
		return dc.Snapshot{}, dc.ErrRejected
	}
	attempt := fmt.Sprintf("%d.%d", run.ReopenEpoch, run.RunEpoch)
	lock := t.Model != "" || t.Launcher != "" || t.Effort != "" || t.Channel != "" || t.Runtime != "" || t.Pool != "" || t.RolePipeline != nil || kind == "unknown" || kind == "research"
	return dc.Seal(dc.Snapshot{Todo: t.TodoID, Revision: dc.Digest(t.planID, attempt, material.Revision(), kind), Requirements: material.Revision(), Attempt: attempt, Policy: "v1", Phase: "initial", Kind: kind, Routes: append([]string{}, c.Routes[kind]...), Signal: "none", Locked: lock}), nil
}

func (s *Service) initialDispatch(ctx context.Context, t *PlanTask, params map[string]any) func(string, string, string, string) {
	return s.startPolicy(ctx, t, params, false)
}

// Production always passes false. Only the isolated harness can exercise live policy.
func (s *Service) startPolicy(ctx context.Context, t *PlanTask, params map[string]any, isolated bool) func(string, string, string, string) {
	if t.planID == "" || t.run == nil || s.ext == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 450*time.Millisecond)
	defer cancel()
	raw, err := s.getDispatchMode(ctx)
	if err != nil {
		return nil
	}
	cfg, err := dc.Parse([]byte(raw))
	if err != nil || cfg.Mode == "off" || cfg.Mode == "live" && !isolated {
		return nil
	}
	q, err := s.dispatchSnapshot(ctx, t, cfg)
	if err != nil {
		return nil
	}
	t.dispatchActionKey = q.Key
	prior := t.Tier
	evaluate := func(ctx context.Context, commit dc.Commit) (dc.Proposal, error) {
		b, err := s.dispatchAdvice(ctx, cfg, q)
		if err != nil {
			return dc.Proposal{}, err
		}
		g := dc.Gate{Mode: cfg.Mode, Route: cfg.Route, Lease: q.Attempt, Authorized: len(cfg.Projects) > 0, Budget: len(q.Routes) > 0}
		return dc.Apply(ctx, q, b, g, commit)
	}
	audit := func(mid, sid, model, effort string, p dc.Proposal, err error) {
		status := "proposed"
		if err != nil {
			status = "unavailable"
		} else if cfg.Mode == "live" {
			status = "validated"
		}
		s.workEvent(mid, sid, "dispatch_"+cfg.Mode, map[string]any{"todo_id": q.Todo, "attempt_id": q.Attempt, "action_key": q.Key, "task_type": q.Kind, "original_tier": prior, "requested_model": model, "requested_effort": effort, "action": p.Action, "route": p.Route, "reason": p.Reason, "status": status})
	}
	if cfg.Mode == "shadow" {
		return func(mid, sid, model, effort string) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if now, err := s.getDispatchMode(ctx); err != nil || now != raw {
					return
				}
				p, err := evaluate(ctx, nil)
				audit(mid, sid, model, effort, p, err)
			}()
		}
	}
	if !cfg.Route || q.Locked || !s.collaborationRolesEnabled(ctx) {
		return nil
	}
	p, err := evaluate(ctx, func(ctx context.Context, q dc.Snapshot, p dc.Proposal, g dc.Gate, key string) error {
		now, err := s.getDispatchMode(ctx)
		if err != nil || now != raw {
			return dc.ErrRejected
		}
		latest, err := s.dispatchSnapshot(ctx, t, cfg)
		if err != nil || latest.Key != key || ctx.Err() != nil {
			return dc.ErrRejected
		}
		profile, err := s.models().ActiveTiers(ctx)
		if err != nil || profile == nil {
			return dc.ErrRejected
		}
		role := dispatchRole(q.Kind, cfg.Roles[p.Route], profile.Tiers)
		if role == "" {
			return dc.ErrRejected
		}
		params["tier"], t.Tier, t.Resolved = role, role, nil
		return nil
	})
	return func(mid, sid, model, effort string) { audit(mid, sid, model, effort, p, err) }
}

// Never synthesize a role when the active profile lacks the requested preset.
func dispatchRole(kind, configured string, tiers map[string]models.ModelTier) string {
	var role string
	switch kind {
	case "architecture", "complex_plan":
		role = "architecture"
	case "plan", "research":
		role = "core"
	case "development", "frontend":
		role = "dev"
	case "review":
		role = "review"
	case "visual":
		role = "design"
	case "diagnose":
		role = "diagnose"
	default:
		return ""
	}
	if configured != "" && configured != role {
		return ""
	}
	tier, ok := tiers[role]
	if !ok {
		return ""
	}
	list := tier.List()
	if len(list) == 0 || list[0].Launcher == "" || list[0].Model == "" {
		return ""
	}
	return role
}
