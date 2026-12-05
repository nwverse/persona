package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Tool loading policy (ST1 of the unified MCP tool folding design, #23568): the tables and the decision rule live
// in the pure, standard-library package server/internal/toolfold. This file is the assistant-root adapter: it reads
// the Service settings and session facts, builds toolfold.Input, applies the marks to a copy of the node's list and
// owns the two assistant.tool_folding* settings. With assistant.tool_folding off (the default) Decide runs the
// migrated legacy rule mark for mark, so the wire output is byte-identical to the pre-ST1 withToolLoading (golden
// tests in toolfold and the root loading tests pin it).

// Root aliases keep the assistant package's existing call sites and pinned tests on the tables' single home in
// toolfold. The tables themselves are not duplicated here.
var (
	coreTools           = toolfold.LegacyCoreTools
	leaderCoreTools     = toolfold.LegacyLeaderCoreTools
	workGuideTools      = toolfold.WorkGuideTools
	taskKernelToolNames = toolfold.TaskKernelToolNames
	grantSafeTools      = toolfold.GrantSafeTools
)

// withToolLoading is the switch-off path: a conversation's tools with DeferLoading set by the manager alone,
// whatever the list came with. See toolfold.Decide (legacy mode) for the rule and its golden coverage.
func (s *Service) withToolLoading(ctx context.Context, self string, tools []proto.Tool, deferring bool) []proto.Tool {
	cfg := s.settings(ctx)
	taskKernel := cfg.tasksKernelOn()
	guide := deferring && cfg.workGuideOn() && toolSetOf(ctx) == ""
	cleanRound := guide && s.cleanRoundSession(self)
	deferring = deferring && !(cfg.LoadAllTools != nil && *cfg.LoadAllTools)
	plan := toolfold.Decide(toolfold.NewInput(toolfold.SceneMain, toolNamesOf(tools),
		toolfold.WithDeferring(deferring),
		toolfold.WithLeader(deferring && s.isLeader(ctx, self)),
		toolfold.WithPageRoutine(deferring && s.isPageRoutineSession(ctx, self)),
		toolfold.WithGuide(guide), toolfold.WithCleanRound(cleanRound),
		toolfold.WithTaskKernel(taskKernel), toolfold.WithSettingsV2(cfg.SettingsV2.enabled())))
	return applyToolPlan(tools, plan)
}

// withToolFolding is the assistant.tool_folding=on path (ST1 manager annotation; the protocol meta-tools and the
// personad mcp advertisement arrive in ST2). It returns the marked list and whether the new fold engages; the
// caller puts "folding": true on the reply only when it does.
func (s *Service) withToolFolding(ctx context.Context, self string, scene toolfold.Scene, tools []proto.Tool, deferring bool) ([]proto.Tool, bool) {
	cfg := s.settings(ctx)
	taskKernel := cfg.tasksKernelOn()
	guide := deferring && cfg.workGuideOn() && toolSetOf(ctx) == ""
	cleanRound := guide && s.cleanRoundSession(self)
	loadAll := cfg.LoadAllTools != nil && *cfg.LoadAllTools
	legacyDefer := deferring && !loadAll
	plan := toolfold.Decide(toolfold.NewInput(scene, toolNamesOf(tools),
		toolfold.WithFolding(true), toolfold.WithLoadAll(loadAll), toolfold.WithDeferring(legacyDefer),
		toolfold.WithLeader(legacyDefer && s.isLeader(ctx, self)),
		toolfold.WithPageRoutine(legacyDefer && s.isPageRoutineSession(ctx, self)),
		toolfold.WithGuide(guide), toolfold.WithCleanRound(cleanRound),
		toolfold.WithTaskKernel(taskKernel), toolfold.WithSettingsV2(cfg.SettingsV2.enabled()),
		toolfold.WithSizes(toolSizesOf(tools))))
	return applyToolPlan(tools, plan), plan.Fold()
}

// toolFoldingScene derives the toolfold scene from the same session facts the list builder and the legacy loader
// use. It is a root adapter fact: toolfold is pure and never reads sessions.
func (s *Service) toolFoldingScene(ctx context.Context, machine, session string, assistant, guest bool, tools []proto.Tool) toolfold.Scene {
	if guest || s.isGuest(ctx, machine, session) {
		return toolfold.SceneGuest
	}
	if !assistant {
		names := toolNameSet(tools)
		if names["task_plan"] && names["task_review"] {
			return toolfold.SceneAgentLeader
		}
		return toolfold.SceneAgent
	}
	switch toolSetOf(ctx) {
	case toolSetSupervise:
		return toolfold.SceneBackground
	case toolSetAside:
		return toolfold.SceneAside
	}
	if s.asideListing(ctx, machine, session) {
		return toolfold.SceneAside
	}
	if role, known := s.toolVisibilityRole(ctx, machine, session); known {
		switch role {
		case assistantwire.ToolRoleLeader:
			return toolfold.SceneLeader
		case assistantwire.ToolRoleBackground:
			return toolfold.SceneBackground
		case assistantwire.ToolRoleMain:
			return toolfold.SceneMain
		}
	}
	if s.agentCallerSpace(ctx, machine, session) != "" {
		return toolfold.SceneSpace
	}
	return toolfold.SceneOrdinary
}

// applyToolPlan copies the given list (the node's list may be shared) and applies the plan's per-index marks.
func applyToolPlan(tools []proto.Tool, plan toolfold.Plan) []proto.Tool {
	out := slices.Clone(tools)
	for i := range out {
		out[i].WorkGuideTool = plan.WorkGuideAt(i)
		out[i].DeferLoading = plan.DeferAt(i)
	}
	return out
}

func toolNamesOf(tools []proto.Tool) []string {
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name
	}
	return names
}

func toolNameSet(tools []proto.Tool) map[string]bool {
	set := make(map[string]bool, len(tools))
	for _, t := range tools {
		set[t.Name] = true
	}
	return set
}

// toolSizesOf measures each tool's compact {"name","description","inputSchema"} definition bytes, the same unit the
// toolfold core budget tests measure with prompts.Tool.
func toolSizesOf(tools []proto.Tool) map[string]int {
	sizes := make(map[string]int, len(tools))
	for _, t := range tools {
		raw, err := json.Marshal(struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		}{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		if err != nil {
			sizes[t.Name] = len(t.Name) + len(t.Description) + len(t.InputSchema)
			continue
		}
		sizes[t.Name] = len(raw)
	}
	return sizes
}

// toolFoldingOn reads assistant.tool_folding (off by default). In ST1 it changes only the manager's marks and the
// reply's folding flag; the protocol folding is ST2.
func (s *Service) toolFoldingOn(ctx context.Context) bool {
	v := s.settings(ctx).ToolFolding
	return v != nil && *v
}

// toolFoldingSensitiveMode reads assistant.tool_folding_sensitive ("exclude" by default; "fold" keeps S2 folded
// only). ST1 stores and exposes the setting; the S2 exclusion wiring is ST4.
func (s *Service) toolFoldingSensitiveMode(ctx context.Context) string {
	if m := s.settings(ctx).ToolFoldingSensitive; m == toolfold.SensitiveModeFold {
		return toolfold.SensitiveModeFold
	}
	return toolfold.SensitiveModeExclude
}

// notifyMCPChangesAfterApply wraps a setting change's apply so the tool watch is woken after the save, matching
// setLoadAllTools: every watch this wakes then lists tools with the new decision.
func (s *Service) notifyMCPChangesAfterApply(change *ownChange) *ownChange {
	if change == nil || change.apply == nil {
		return change
	}
	apply := change.apply
	change.apply = func(ctx context.Context) (string, error) {
		out, err := apply(ctx)
		if err == nil {
			s.mcpChanges.Notify()
		}
		return out, err
	}
	return change
}

func (s *Service) setToolFolding(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	change, err := s.setBoolSetting(ctx, v, s.toolFoldingOn, "assistant.tool_folding is unchanged",
		func(l i18n.Lang, before, after string) string {
			return i18n.T(l, "assistant-settings_tool.change_tool_folding", i18n.Args{"before": before, "after": after})
		}, func(v *Settings) **bool { return &v.ToolFolding },
		"assistant.tool_folding is %v: running conversations are sent their new tool list now, and new ones use the scene core sets.")
	if err != nil {
		return change, err
	}
	return s.notifyMCPChangesAfterApply(change), nil
}

func (s *Service) setToolFoldingSensitive(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var mode string
	if err := json.Unmarshal(v, &mode); err != nil ||
		(mode != toolfold.SensitiveModeExclude && mode != toolfold.SensitiveModeFold) {
		return nil, errors.New("value must be exclude or fold")
	}
	before := s.toolFoldingSensitiveMode(ctx)
	if mode == before {
		return &ownChange{summary: "assistant.tool_folding_sensitive is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	modeName := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.tool_folding_sensitive_"+m)
	}
	change := &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_tool_folding_sensitive",
				i18n.Args{"before": modeName(l, before), "after": modeName(l, mode)})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error {
				v.ToolFoldingSensitive = mode
				return nil
			}); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return fmt.Sprintf("assistant.tool_folding_sensitive is %s now.", mode), nil
		},
	}
	return s.notifyMCPChangesAfterApply(change), nil
}

// loadAllTools: every Persona tool loads up front (assistant.load_all_tools, off by default).
func (s *Service) loadAllTools(ctx context.Context) bool {
	v := s.settings(ctx).LoadAllTools
	return v != nil && *v
}

func (s *Service) setLoadAllTools(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	change, err := s.setBoolSetting(ctx, v, s.loadAllTools, "assistant.load_all_tools is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_load_all_tools", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.LoadAllTools },
		"assistant.load_all_tools is %v: running conversations are sent their new tool list now, and new ones start with it "+
			"(a conversation on a computer whose Persona is older than tool refresh keeps its tools until its process restarts).")
	if err != nil || change.apply == nil {
		return change, err
	}
	return s.notifyMCPChangesAfterApply(change), nil
}
