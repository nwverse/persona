package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/trackapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Track kinds (#13472, docs/assistant/health.md "Tracks and kinds"). A kind is what its tracks do: a config whose every
// field picks one of the options defined in trackapi (a new option is a code change; a new combination is a new kind,
// config only). The built-in kinds are the manager's; the user's are rows (assistant_track_kinds). Nothing branches on
// a kind's name: every decision reads a field of the track's effective config (its kind's, with what the track sets).

// The core owns orchestration and the headless health policy. Domain-space
// kinds are declarative extension contributions.
const (
	trackKindOrchestration = trackapi.KindOrchestration
	trackKindHealth        = trackapi.KindHealth
)

// The root's names for sceneuse's types and constants, which its files and tests use. The library owns the rules;
// these aliases keep the call sites in the assistant's track language.
type (
	scene     = sceneuse.Scene
	usageRule = sceneuse.UsageRule
	infoUse   = sceneuse.InfoUse
)

const (
	sceneSourceTrack = sceneuse.SceneSourceTrack
	sceneElsewhere   = sceneuse.SceneElsewhere
	sceneHandOff     = sceneuse.SceneHandOff
	sceneLockScreen  = sceneuse.SceneLockScreen
	sceneOthers      = sceneuse.SceneOthers
	sceneExtension   = sceneuse.SceneExtension
	sceneKBWrite     = sceneuse.SceneKBWrite
)

const (
	usageAllow    = sceneuse.UsageAllow
	usageRelevant = sceneuse.UsageRelevant
	usageMinimal  = sceneuse.UsageMinimal
	usageRedact   = sceneuse.UsageRedact
	usageConfirm  = sceneuse.UsageConfirm
	usageDeny     = sceneuse.UsageDeny
)

// scenes are the seven scenes in their order (sceneuse.Scenes). Only the root's tests read it.
var scenes = sceneuse.Scenes()

// trackKindAll is a usage rule's category for every category, general and unknown information included.
const trackKindAll = trackapi.UsageCategoryAll

// usageTables is the shared scene/rule table owned by trackapi.
var usageTables = trackapi.UsageTables()

// usage is what info may do in scene sc (sceneuse's Usage, on usageTables); grant is the reading extension's, for
// sceneExtension only.
func usage(info infoUse, sc scene, grant extensionGrant) usageRule {
	return usageTables.Usage(info, sc, grant.scope)
}

// baseUsage is usage before the track's rules (sceneuse.BaseUsage). Only track_settings_test.go calls it.
func baseUsage(info infoUse, sc scene, grant extensionGrant) usageRule {
	return sceneuse.BaseUsage(info, sc, grant.scope)
}

// builtinKindConfigs contains only the core orchestration kind. Health keeps
// its own headless policy kind. Domain-space kinds come from enabled extensions.
func builtinKindConfigs() map[string]assistantwire.TrackKindConfig {
	attention := assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"}
	return map[string]assistantwire.TrackKindConfig{
		trackKindOrchestration: {Schema: assistantwire.TrackKindSchema, Template: trackTemplateAssistant, Context: "engineering",
			DefaultCategories: []string{}, TagFocus: []string{}, Rhythms: []assistantwire.TrackRhythm{}, Attention: attention,
			Supervision: "leaders", Usage: []assistantwire.TrackUsageRule{}, Assembly: "assistant", Channels: []string{}},
		trackKindHealth: {Schema: assistantwire.TrackKindSchema, Template: trackTemplateHealth, Context: "track",
			DefaultCategories: []string{categoryHealth}, TagFocus: []string{categoryHealth}, Rhythms: []assistantwire.TrackRhythm{}, Attention: attention,
			Supervision: "none", Usage: []assistantwire.TrackUsageRule{{Scene: "kb_write", Category: "*", Rule: "deny"}}, Assembly: "track", Channels: []string{}},
	}
}

// builtinKindOrder lists the headless kinds the core owns.
var builtinKindOrder = []string{trackKindOrchestration, trackKindHealth}

// errKindSchema is a kind config newer than this manager knows.
var errKindSchema = trackapi.ErrKindSchema

func parseKindConfig(raw []byte) (assistantwire.TrackKindConfig, error) {
	return trackapi.ParseKindConfig(raw)
}

func normalKindConfig(c assistantwire.TrackKindConfig) (assistantwire.TrackKindConfig, error) {
	return trackapi.NormalKindConfig(c)
}

func tightensUsage(u assistantwire.TrackUsageRule) error {
	return trackapi.TightensUsage(u)
}

func effectiveTrackConfig(kind assistantwire.TrackKindConfig, template string, cats []string, override []byte) (assistantwire.TrackKindConfig, error) {
	return trackapi.EffectiveTrackConfig(kind, template, cats, override)
}
