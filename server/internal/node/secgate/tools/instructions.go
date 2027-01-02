package tools

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

type preparationRequest[D any] struct {
	Dir               string                             `json:"dir"`
	MCPMounts         assistantwire.AssistantMCPMounts   `json:"mcp_mounts"`
	PinnedSkills      assistantwire.PinnedSkillSelection `json:"pinned_skills"`
	ClaudeMD          string                             `json:"claude_md"`
	WorkGuideMD       string                             `json:"work_guide_md"`
	WorkGuideFeatures nodeproto.WorkGuideFeatures        `json:"work_guide_features"`
	ViewsGuideMD      string                             `json:"views_guide_md"`
	SettingsV2        *bool                              `json:"settings_v2"`
	// NonClaude carries runtime-neutral instructions.
	NonClaude nodeproto.AssistantInstructionVariants `json:"non_claude_instructions"`
	// ExtensionInstructionsIndex carries opt-in indexed extension instructions and managed reference files.
	ExtensionInstructionsIndex *nodeproto.ExtensionInstructionsIndex `json:"extension_instructions_index,omitempty"`
	// Connectors are the hub's signed in: the built-in skills that need one go in the directory (Requires).
	Connectors []string `json:"connectors"`
	// CLIs are their command lines (name → connector id), on the assistant's PATH (node/secgate/tools/prepare.go).
	CLIs map[string]string `json:"clis"`
	// PluginSkills are the hub's plugins' skills (nil from a hub without plugins: those kept stay).
	PluginSkills []assistantskills.PluginSkill `json:"plugin_skills"`
	nodeproto.WorkspaceInstructions
	// DenyDirs are the directories (relative to HOME, as Dir) of the tracks the assistant's other
	// conversations' Read and Edit are denied, each with its track's slug (nodeproto.DenyDirs, healthdeny.go);
	// nil from a manager that does not send them: the list kept stays.
	DenyDirs []D `json:"deny_dirs"`
	// Space names a track's own directory (nodeproto.TrackSpaces, node/assistant/space.go); nil for the
	// assistant's and the health space's.
	Space *struct {
		Slug           string `json:"slug"`
		InitialSpaceMD string `json:"initial_space_md"`
	} `json:"space"`
	// TrackKind is the kind of the directory's track (orchestration for the assistant's own), which its
	// processes get as PERSONA_TRACK_KIND (track_kind_env.go); "" from a manager that does not say it.
	TrackKind string `json:"track_kind"`
	// Categories are the default information categories of the directory's track ([] for general), which its
	// processes get as PERSONA_CATEGORIES (categories_env.go); nil from a manager that does not say them.
	Categories *[]string `json:"categories"`
	// PromptProfile is "direct" for the manager's direct prompt profile (direct_prompt.go); "" is standard.
	// SupervisionReference carries the complete policy for direct and slim guided main conversations.
	PromptProfile        string `json:"prompt_profile"`
	SupervisionReference string `json:"supervision_reference"`
}

// DecodePreparation leaves the host's track directory policy in its own type.
func DecodePreparation[D any](params json.RawMessage) (preparationRequest[D], error) {
	var a preparationRequest[D]
	if err := json.Unmarshal(params, &a); err != nil || a.Dir == "" || strings.Contains(a.Dir, "..") {
		return a, fmt.Errorf("bad assistant dir")
	}
	return a, nil
}

// Apply publishes the skills, mounts and instructions for one prepare together.
// A runtime refresh must not restore an older instruction file halfway through.
func (a preparationRequest[D]) Apply(p *Preparations, owner *nodeassistant.Owner, dir, dataDir, home, bin, trackKind string, logger *log.Logger) (map[string]any, error) {
	p.skillsMu.Lock()
	defer p.skillsMu.Unlock()
	fullClaudeMD := a.ClaudeMD
	fullNonClaudeMD := a.NonClaude.Full
	nonClaudeMD := a.NonClaude.Full
	compactViews := false
	if a.Space == nil {
		if idx := a.ExtensionInstructionsIndex; idx != nil && len(idx.Guides) > 0 {
			if err := nodeassistant.SyncExtensionGuideFiles(dir, idx.Guides); err != nil {
				logger.Printf("assistant: extension guides fallback to inline: %v", err)
			} else {
				a.ClaudeMD = cmp.Or(idx.ClaudeMD, a.ClaudeMD)
				a.WorkGuideMD = cmp.Or(idx.WorkGuideMD, a.WorkGuideMD)
				a.ViewsGuideMD = cmp.Or(idx.ViewsGuideMD, a.ViewsGuideMD)
				if idx.NonClaude.Full != "" {
					a.NonClaude = idx.NonClaude
					nonClaudeMD = a.NonClaude.Full
				}
			}
		} else if err := nodeassistant.SyncExtensionGuideFiles(dir, nil); err != nil {
			logger.Printf("assistant: cleanup extension guides: %v", err)
		}
	}
	// Before every message: a connector signed out since the last one takes its skill (and tg) away.
	p.Store(dir, NewPreparation(assistantskills.Selection{
		Connectors: a.Connectors, WorkGuide: a.WorkGuideMD != "", WorkGuideFeatures: a.WorkGuideFeatures,
		SettingsSkill: a.SettingsV2 == nil || *a.SettingsV2,
	}, a.CLIs).WithPrompt(a.Space != nil, a.PromptProfile, a.SupervisionReference).
		WithTrack(trackKind, a.Categories))
	owner.SetMCPMounts(dir, a.MCPMounts)
	var need []string
	if a.PluginSkills != nil {
		var err error
		if need, err = assistantskills.ApplyPlugins(assistantskills.PluginDir(), a.PluginSkills); err != nil {
			a.WorkspaceRules = nil
			logger.Printf("assistant: plugin skills: %v", err)
		}
	}
	if err := p.syncLocked(dir, dataDir, home, bin, logger); err != nil {
		a.WorkspaceRules = nil
		logger.Printf("assistant: skills: %v", err)
	} else {
		workReady := a.WorkGuideMD != "" && assistantskills.WorkGuideReady(dir)
		switch {
		case a.ViewsGuideMD != "" && assistantskills.ViewsGuideReady(dir) && (a.WorkGuideMD == "" || workReady):
			// This is the final compact form: if work guidance was requested, its skill is ready too.
			a.ClaudeMD = a.ViewsGuideMD
			nonClaudeMD = cmp.Or(a.NonClaude.Views, nonClaudeMD)
			compactViews = true
		case workReady:
			// Keep the complete view procedure until its own managed skill is ready.
			a.ClaudeMD = a.WorkGuideMD
			nonClaudeMD = cmp.Or(a.NonClaude.WorkGuide, nonClaudeMD)
		}
	}
	shared := assistantskills.AppendWorkspaceSections(dir, a.WorkspaceInstructions, a.PluginSkills,
		a.PinnedSkills, p.Selection(dir), &a.ClaudeMD, &fullClaudeMD, &nonClaudeMD, &fullNonClaudeMD)
	p.SetWorkspace(dir, a.WorkspaceBaseline, shared)
	if a.Space != nil {
		spaceMD, err := nodeassistant.PrepareSpaceDir(dir, a.Space.Slug, a.Space.InitialSpaceMD)
		if err != nil {
			return nil, err
		}
		md := nodeassistant.SpaceInstructions(a.ClaudeMD, spaceMD)
		if err := nodeassistant.WriteAssistantInstructionFiles(dir, md, md); err != nil {
			return nil, err
		}
		return map[string]any{"cwd": dir, "plugin_skills_need": need, "space_md_digest": spacedocadapt.Read(spaceMD).Digest}, nil
	}
	// Keep the complete source beside compact instructions. A later per-send skill sync can revoke readiness;
	// assistantRuntimeSkills restores these bytes instead of leaving a compact prompt with a personal guide.
	mode := nodeassistant.AssistantInstructionModeFull
	if compactViews {
		mode = nodeassistant.AssistantInstructionModeViews
	}
	if err := nodeassistant.WriteIfChanged(filepath.Join(dir, nodeassistant.AssistantInstructionFallback), []byte(fullClaudeMD)); err != nil {
		return nil, err
	}
	nonClaudeFallback := filepath.Join(dir, nodeassistant.AssistantNonClaudeFallback)
	if fullNonClaudeMD != "" {
		if err := nodeassistant.WriteIfChanged(nonClaudeFallback, []byte(fullNonClaudeMD)); err != nil {
			return nil, err
		}
	} else if err := os.Remove(nonClaudeFallback); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := nodeassistant.WriteIfChanged(filepath.Join(dir, nodeassistant.AssistantInstructionMode), []byte(mode)); err != nil {
		return nil, err
	}
	if err := nodekit.WriteSupervisionReference(dir, a.PromptProfile, a.SupervisionReference, nodeassistant.WriteIfChanged); err != nil {
		if a.PromptProfile == nodekit.PromptProfileDirect {
			return nil, err
		}
		logger.Printf("assistant: guided supervision reference unavailable, keeping inline instructions: %v", err)
	}
	if err := nodeassistant.WriteAssistantInstructionFiles(dir, a.ClaudeMD, nonClaudeMD); err != nil {
		return nil, err
	}
	return map[string]any{"cwd": dir, "plugin_skills_need": need}, nil
}
