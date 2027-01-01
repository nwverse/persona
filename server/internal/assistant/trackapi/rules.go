package trackapi

import (
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Core built-in track kinds and templates.
const (
	KindOrchestration = "orchestration"
	KindHealth        = "health"

	TemplateAssistant = "assistant"
	TemplateSpace     = "space"
	TemplateHealth    = "health"
)

// Information categories normalized across tracks and kinds (docs/assistant/health.md).
const (
	CategoryHealth        = "health"
	CategoryFinance       = "finance"
	CategoryRelationships = "relationships"
	CategoryEmotion       = "emotion"
	CategoryLegalID       = "legal_id"
	InfoCategoriesVersion = 1
)

// UsageCategoryAll is a usage rule's category covering every category, general and unknown included.
const UsageCategoryAll = "*"

var (
	infoCategories = []string{CategoryHealth, CategoryFinance, CategoryRelationships, CategoryEmotion, CategoryLegalID}
	trackTemplates = []string{TemplateAssistant, TemplateSpace, TemplateHealth}

	trackUsageScenes = map[string]sceneuse.Scene{
		"source_track": sceneuse.SceneSourceTrack,
		"elsewhere":    sceneuse.SceneElsewhere,
		"hand_off":     sceneuse.SceneHandOff,
		"lock_screen":  sceneuse.SceneLockScreen,
		"others":       sceneuse.SceneOthers,
		"extension":    sceneuse.SceneExtension,
		"kb_write":     sceneuse.SceneKBWrite,
	}
	trackUsageRules = map[string]sceneuse.UsageRule{
		"allow":    sceneuse.UsageAllow,
		"relevant": sceneuse.UsageRelevant,
		"minimal":  sceneuse.UsageMinimal,
		"redact":   sceneuse.UsageRedact,
		"confirm":  sceneuse.UsageConfirm,
		"deny":     sceneuse.UsageDeny,
	}
	usageTables = sceneuse.NewTables(trackUsageScenes, trackUsageRules, UsageCategoryAll)

	// trackIconPattern is a design-system icon token's name: never an SF Symbol's (they have dots) or a color.
	trackIconPattern = lazyre.New(`^[a-z][a-zA-Z0-9_]{0,63}$`)

	// ErrKindSchema reports a kind config newer than this assistant knows.
	ErrKindSchema = fmt.Errorf("the kind's config is newer than this assistant (schema above %d): update the assistant", assistantwire.TrackKindSchema)

	// errUsageLooser reports a usage rule looser than the assistant's own: a kind or a track can only tighten.
	errUsageLooser = errors.New("looser than the assistant's own rule: a kind or a track can only tighten how information is used")
)

// UsageTables returns the shared scene/rule tables used to evaluate track usage policies.
func UsageTables() sceneuse.Tables { return usageTables }

// NormalCategories returns cats in canonical form: known categories only, deduplicated, in canonical order.
// ok is false when any entry was not a known category (it is omitted).
func NormalCategories(cats []string) (out []string, ok bool) {
	return infotagcap.Normalize(cats, infoCategories)
}

// ValidTrackIcon reports whether icon is empty or a valid design-system icon token name.
func ValidTrackIcon(icon string) bool { return icon == "" || trackIconPattern.MatchString(icon) }

// ValidKindSlug reports whether slug may name a user-defined kind (a valid track slug that is not a built-in kind).
func ValidKindSlug(slug string) bool {
	return identity.ValidTrackSlug(slug) && slug != KindOrchestration && slug != KindHealth
}

// TightensUsage checks that u is at least as strict as the assistant's own rule for every piece of information it
// covers: of its category, or (for "*") of any category, general and unknown included, outside the track it came from.
func TightensUsage(u assistantwire.TrackUsageRule) error {
	sc, ok := trackUsageScenes[u.Scene]
	if !ok {
		return fmt.Errorf("scene: %q is not one", u.Scene)
	}
	rule, ok := trackUsageRules[u.Rule]
	if !ok {
		return fmt.Errorf("rule: %q is not one", u.Rule)
	}
	var floor sceneuse.UsageRule
	switch {
	case u.Category == UsageCategoryAll:
		floor = usageTables.Usage(sceneuse.InfoUse{SourceTrack: "-"}, sc, sceneuse.Grant{})
	case slices.Contains(infoCategories, u.Category):
		floor = usageTables.Usage(sceneuse.InfoUse{Categories: []string{u.Category}, Known: true, SourceTrack: "-"}, sc, sceneuse.Grant{})
	default:
		return fmt.Errorf("category: %q is not an information category or %q", u.Category, UsageCategoryAll)
	}
	if rule < floor {
		return errUsageLooser
	}
	return nil
}

// ParseKindConfig reads and normalizes a kind's config from its stored JSON.
func ParseKindConfig(raw []byte) (assistantwire.TrackKindConfig, error) {
	return trackdispatch.ParseKindConfig(raw, NormalKindConfig, ErrKindSchema)
}

// NormalKindConfig checks every field of c against its allowed options and returns it in normal form.
func NormalKindConfig(c assistantwire.TrackKindConfig) (assistantwire.TrackKindConfig, error) {
	return trackdispatch.NormalKindConfig(c, trackTemplates, ValidTrackIcon, NormalCategories, TightensUsage, ErrKindSchema)
}

// EffectiveTrackConfig computes a track's effective config from its kind config, template, default categories, and override.
func EffectiveTrackConfig(kind assistantwire.TrackKindConfig, template string, cats []string, override []byte) (assistantwire.TrackKindConfig, error) {
	return trackdispatch.EffectiveTrackConfig(kind, template, cats, override, NormalKindConfig, NormalCategories)
}
