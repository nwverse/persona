package instprep

import (
	"context"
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

// Workspace scopes one preparation to the directory shared by its readers.
// A zero workspace has no discovered tools or approved skill excerpts.
type Workspace struct {
	space, language string
	binding         exttools.SpaceBinding
	private         bool
	connectors      []string
	tools           []string
	visibility      assistantwire.ToolVisibilityDecision
}

func NewWorkspace(space, language string, connectors []string, binding exttools.SpaceBinding, private bool) Workspace {
	return Workspace{space: space, language: language, connectors: connectors, binding: binding, private: private}
}

// Discover intersects the live catalog with the policies of the readers of
// this directory. Main and direction leads can share the same files. A space
// can likewise have a lead. No single session's grant may enlarge that set.
func (w *Workspace) Discover(ctx context.Context, catalog func(context.Context, bool) []proto.Tool,
	ext exttools.Provider, folding bool, sensitive string, policy *assistantwire.ToolVisibilityPolicies, known bool,
	sessions []proto.Session, machine string, canonical func(string) string) []string {
	w.tools = nil
	w.visibility = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}
	if !known || policy == nil {
		return nil
	}
	var session string
	if len(sessions) > 0 {
		session = sessions[0].SessionID
	}
	scope := connector.WithSpaceToolCallScope(ctx, true, w.space, true, false, session, w.binding)
	tools := catalog(scope, true)
	call := exttools.NewSpaceCall(true, w.space, true, session, false, false)
	tools = exttools.FilterSpaceTools(ctx, tools, ext, call, w.binding)
	role, scene := assistantwire.ToolRoleMain, toolfold.SceneMain
	if w.space != "" {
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
	w.tools = foldadapt.Names(tools)
	return slices.Clone(w.tools)
}

// Assemble gives every runtime and fallback the same shared baseline. Only
// the main directory may include package instructions, data or guide indexes.
func (w Workspace) Assemble(mode string, plugins assistantwire.WorkspacePlugins, full, work, views string, other nodeproto.AssistantInstructionVariants) VariantOutputs {
	var ext PreparedExtensions
	if w.space == "" {
		ext = PrepareExtensionInstructions(mode, plugins.Instructions, plugins.InstructionBlocks)
	}
	// Keep legacy instruction bytes and ordering intact. The node appends
	// the shared baseline once, after choosing its runtime and guide variant.
	out := AssembleVariants(NewVariantInputs(full, work, views, other, true, ext))
	out.guidesDigest = ext.GuidesDigest()
	out.language, out.baseline = w.language, prompts.RenderWorkspaceRules(w.language, w.tools)
	out.digests, out.files, out.approved = w.skillInventory(plugins.Skills.Raw())
	return out
}

// Inventory includes the baseline in the prepare cache key even when the
// selected guide and every installed skill remain unchanged.
func (o VariantOutputs) Inventory() (string, bool, string, string) {
	return o.digests, o.files, o.guidesDigest, o.baseline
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
	if w.private || r == nil || r.Source == "" || (r.Tool == "") == (r.Command == "") {
		return false
	}
	if r.Tool != "" {
		return slices.Contains(w.tools, r.Tool)
	}
	name := r.GateTool
	if name == "" {
		name = r.Command
	}
	return w.visibility.Allows(name) && (r.Connector == "" || slices.Contains(w.connectors, r.Connector))
}
