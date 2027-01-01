package instprep

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Plugins keeps legacy inline instructions separate from opt-in skill excerpts.
type Plugins struct {
	Instructions      string                                    `json:"instructions"`
	InstructionBlocks []assistantwire.ExtensionInstructionBlock `json:"instruction_blocks"`
	Skills            json.RawMessage                           `json:"skills"`
}

type Workspace struct {
	Space, Language string
	Binding         exttools.SpaceBinding
	Private         bool
	Connectors      []string
	Tools           []string
	visibility      assistantwire.ToolVisibilityDecision
}

// Discover intersects the live catalog with the policies of the readers of
// this directory. Main and direction leads can share the same files. A space
// can likewise have a lead. No single session's grant may enlarge that set.
func (w *Workspace) Discover(ctx context.Context, catalog func(context.Context, bool) []proto.Tool,
	ext exttools.Provider, folding bool, sensitive string, policy *assistantwire.ToolVisibilityPolicies, known bool,
	sessions []proto.Session, machine string, canonical func(string) string) {
	w.Tools = nil
	w.visibility = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}
	if !known || policy == nil {
		return
	}
	var session string
	if len(sessions) > 0 {
		session = sessions[0].SessionID
	}
	scope := connector.WithSpaceToolCallScope(ctx, true, w.Space, true, false, session, w.Binding)
	tools := catalog(scope, true)
	call := exttools.NewSpaceCall(true, w.Space, true, session, false, false)
	tools = exttools.FilterSpaceTools(ctx, tools, ext, call, w.Binding)
	role, scene := assistantwire.ToolRoleMain, toolfold.SceneMain
	if w.Space != "" {
		role, scene = assistantwire.ToolRoleOrdinary, toolfold.SceneSpace
	}
	now := time.Now()
	decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	foldadapt.ApplyVisibilityRule(&decision, policy.Roles[role], now)
	foldadapt.ApplyVisibilityRule(&decision, policy.Roles[assistantwire.ToolRoleLeader], now)
	for _, r := range policy.Sessions {
		if canonical(r.Machine.String()) == canonical(machine) && slices.ContainsFunc(sessions, func(c proto.Session) bool { return c.SessionID == r.Session.String() }) {
			foldadapt.ApplyVisibilityRule(&decision, r.ToolVisibilityRule, now)
		}
	}
	w.visibility = decision
	tools = decision.Filter(tools, compat.MCPToolIdentity)
	if folding {
		sensitivity := foldadapt.SensitivityCallback(ext)
		tools = foldadapt.FilterBaseline(tools, scene, sensitive, sensitivity, decision.Allowlist)
		tools = foldadapt.FilterBaseline(tools, toolfold.SceneLeader, sensitive, sensitivity, decision.Allowlist)
	}
	w.Tools = foldadapt.Names(tools)
}

// Assemble gives every runtime and fallback the same shared baseline. Only
// the main directory may include package instructions, data or guide indexes.
func (w Workspace) Assemble(mode string, plugins Plugins, full, work, views string, other nodeproto.AssistantInstructionVariants) VariantOutputs {
	var ext PreparedExtensions
	if w.Space == "" {
		ext = PrepareExtensionInstructions(mode, plugins.Instructions, plugins.InstructionBlocks)
	}
	shared := prompts.RenderWorkspaceRules(w.Language, w.Tools)
	ext.inlineText += shared
	ext.claudeText += shared
	ext.agentsText += shared
	out := AssembleVariants(NewVariantInputs(full, work, views, other, true, ext))
	out.guidesDigest = ext.GuidesDigest()
	out.language, out.baseline = w.Language, shared
	out.digests, out.files, out.approved = w.skillInventory(plugins.Skills)
	return out
}

func (o VariantOutputs) Inventory() (string, bool, string) {
	return o.digests, o.files, o.guidesDigest
}

func (o VariantOutputs) NeedsSkillCheck() bool { return len(o.approved) != 0 }

// AddParams keeps the full inline form for older nodes. Only a new node
// validates the installed copies and promotes approved excerpts.
func (o VariantOutputs) AddParams(params map[string]any, features nodeproto.WorkGuideFeatures) {
	if o.workGuideMD != "" {
		params["work_guide_md"] = o.workGuideMD
		params["work_guide_features"] = features
	}
	if o.viewsGuideMD != "" {
		params["views_guide_md"] = o.viewsGuideMD
	}
	if o.nonClaude.Full != "" {
		params["non_claude_instructions"] = o.nonClaude
	}
	if o.index != nil {
		params["extension_instructions_index"] = o.index
	}
	params["workspace_baseline"] = o.baseline
	if len(o.approved) > 0 {
		params["workspace_rules"] = o.approved
		params["workspace_language"] = o.language
	}
}

func (w Workspace) admits(r *assistantwire.SkillRule) bool {
	if w.Private || r == nil || r.Source == "" || (r.Tool == "") == (r.Command == "") {
		return false
	}
	if r.Tool != "" {
		return slices.Contains(w.Tools, r.Tool)
	}
	name := r.GateTool
	if name == "" {
		name = r.Command
	}
	return w.visibility.Allows(name) && (r.Connector == "" || slices.Contains(w.Connectors, r.Connector))
}
