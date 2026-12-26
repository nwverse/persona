package uiplacementscatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// GeneratedFile is one repository-relative file emitted from PublicCatalog().
type GeneratedFile struct {
	path    string
	content []byte
}

func (f GeneratedFile) Path() string    { return f.path }
func (f GeneratedFile) Content() []byte { return slices.Clone(f.content) }

// GeneratedFiles returns the deterministic catalog JSON and per-host released constants for all four clients.
func GeneratedFiles() ([]GeneratedFile, error) {
	cat := PublicCatalog()
	jsonBytes, err := GenerateCatalogJSON(cat)
	if err != nil {
		return nil, err
	}
	return []GeneratedFile{
		{path: "spec/ui-placements/catalog.gen.json", content: jsonBytes},
		{path: "web/src/lib/ui-placements-released.gen.ts", content: GenerateWebReleased(cat)},
		{path: "android/core/moduleapi/src/main/kotlin/persona/core/moduleapi/UIPlacementsReleasedGen.kt", content: GenerateAndroidReleased(cat)},
		{path: "apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/UIPlacementsReleasedGen.swift", content: GenerateAppleReleased(cat)},
		{path: "harmony/entry/src/main/ets/core/UIPlacementsReleasedGen.ts", content: GenerateHarmonyReleased(cat)},
	}, nil
}

type mountStateJSON struct {
	Visibility assistantwire.UIPlacementVisibility     `json:"visibility"`
	Slot       assistantwire.UIPlacementSlotID         `json:"slot,omitempty"`
	Variant    assistantwire.UIPlacementEntryVariantID `json:"variant,omitempty"`
}

type entryStateJSON struct {
	Visibility assistantwire.UIPlacementVisibility     `json:"visibility"`
	Slot       assistantwire.UIPlacementSlotID         `json:"slot,omitempty"`
	Variant    assistantwire.UIPlacementEntryVariantID `json:"variant,omitempty"`
	Mounts     map[string]mountStateJSON               `json:"mounts,omitempty"`
}

type scopeEntryJSON struct {
	Released    entryStateJSON `json:"released"`
	Recommended entryStateJSON `json:"recommended"`
}

type entryDefJSON struct {
	ID        assistantwire.UIPlacementID                       `json:"id"`
	Protected bool                                              `json:"protected,omitempty"`
	Scopes    map[assistantwire.UIPlacementScope]scopeEntryJSON `json:"scopes"`
}

type regionScopeStateJSON struct {
	CountRule string                             `json:"count_rule,omitempty"`
	Limit     *int                               `json:"limit,omitempty"`
	Variant   assistantwire.UIPlacementVariantID `json:"variant,omitempty"`
	Order     []assistantwire.UIPlacementID      `json:"order,omitempty"`
}

type scopeRegionJSON struct {
	Released    *regionScopeStateJSON `json:"released,omitempty"`
	Recommended *regionScopeStateJSON `json:"recommended,omitempty"`
}

type regionDefJSON struct {
	RegionID  assistantwire.UIPlacementRegionID                  `json:"region_id"`
	Domain    string                                             `json:"domain"`
	CountRule string                                             `json:"count_rule"`
	Scopes    map[assistantwire.UIPlacementScope]scopeRegionJSON `json:"scopes,omitempty"`
	Entries   []entryDefJSON                                     `json:"entries"`
}

type catalogJSON struct {
	SchemaVersion int             `json:"schema_version"`
	GeneratedBy   string          `json:"generated_by,omitempty"`
	Regions       []regionDefJSON `json:"regions"`
}

func toEntryStateJSON(s EntryState) entryStateJSON {
	out := entryStateJSON{
		Visibility: s.visibility,
		Slot:       s.slot,
		Variant:    s.variant,
	}
	if len(s.mounts) > 0 {
		out.Mounts = make(map[string]mountStateJSON, len(s.mounts))
		for k, v := range s.mounts {
			out.Mounts[k] = mountStateJSON{
				Visibility: v.visibility,
				Slot:       v.slot,
				Variant:    v.variant,
			}
		}
	}
	return out
}

func toRegionScopeStateJSON(r *RegionScopeState) *regionScopeStateJSON {
	if r == nil {
		return nil
	}
	return &regionScopeStateJSON{
		CountRule: r.countRule.String(),
		Limit:     r.limit,
		Variant:   r.variant,
		Order:     r.order,
	}
}

// GenerateCatalogJSON encodes the catalog to canonical indented JSON with a trailing newline.
func GenerateCatalogJSON(cat Catalog) ([]byte, error) {
	wire := catalogJSON{
		SchemaVersion: cat.schemaVersion,
		GeneratedBy:   cat.generatedBy,
		Regions:       make([]regionDefJSON, 0, len(cat.regions)),
	}
	for _, r := range cat.regions {
		rj := regionDefJSON{
			RegionID:  r.regionID,
			Domain:    r.domain,
			CountRule: r.countRule.String(),
			Scopes:    make(map[assistantwire.UIPlacementScope]scopeRegionJSON, len(r.scopes)),
			Entries:   make([]entryDefJSON, 0, len(r.entries)),
		}
		for s, sr := range r.scopes {
			rj.Scopes[s] = scopeRegionJSON{
				Released:    toRegionScopeStateJSON(sr.released),
				Recommended: toRegionScopeStateJSON(sr.recommended),
			}
		}
		for _, e := range r.entries {
			ej := entryDefJSON{
				ID:        e.id,
				Protected: e.protected || e.visibilityLocked,
				Scopes:    make(map[assistantwire.UIPlacementScope]scopeEntryJSON, len(e.scopes)),
			}
			for s, se := range e.scopes {
				ej.Scopes[s] = scopeEntryJSON{
					Released:    toEntryStateJSON(se.released),
					Recommended: toEntryStateJSON(se.recommended),
				}
			}
			rj.Entries = append(rj.Entries, ej)
		}
		wire.Regions = append(wire.Regions, rj)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(wire); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type hostReleasedEntry struct {
	id        string
	protected bool
	state     EntryState
}

type hostReleasedRegion struct {
	regionID  string
	scope     string
	countRule CountRule
	limit     *int
	variant   string
	entries   []hostReleasedEntry
}

func hostRegions(cat Catalog, scopes []assistantwire.UIPlacementScope) []hostReleasedRegion {
	var out []hostReleasedRegion
	for _, region := range cat.regions {
		entryByID := make(map[assistantwire.UIPlacementID]EntryDef, len(region.entries))
		for _, e := range region.entries {
			entryByID[e.id] = e
		}
		for _, scope := range scopes {
			sr, ok := region.scopes[scope]
			if !ok || sr.released == nil || len(sr.released.order) == 0 {
				continue
			}
			hr := hostReleasedRegion{
				regionID:  region.regionID.String(),
				scope:     scope.String(),
				countRule: sr.released.countRule,
				limit:     sr.released.limit,
				variant:   sr.released.variant.String(),
			}
			for _, id := range sr.released.order {
				ed, exists := entryByID[id]
				if !exists {
					continue
				}
				se, ok := ed.scopes[scope]
				if !ok {
					continue
				}
				vis, slot, variant, realMounts := se.released.EffectiveReleased()
				hr.entries = append(hr.entries, hostReleasedEntry{
					id:        id.String(),
					protected: ed.protected || ed.visibilityLocked,
					state: EntryState{
						visibility: vis,
						slot:       slot,
						variant:    variant,
						mounts:     realMounts,
					},
				})
			}
			if len(hr.entries) > 0 {
				out = append(out, hr)
			}
		}
	}
	return out
}

func sortedMountKeys(mounts map[string]MountState) []string {
	keys := slices.Collect(maps.Keys(mounts))
	slices.Sort(keys)
	return keys
}

// GenerateWebReleased generates web/src/lib/ui-placements-released.gen.ts with Web-only released constants.
func GenerateWebReleased(cat Catalog) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by server/internal/assistant/uiplacements/uiplacementscatalog. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: cd server && UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate\n\n")
	b.WriteString("import type { UIPlacementCountRule, UIPlacementVisibility } from \"./ui-placements-wire\";\n\n")
	b.WriteString("export type { UIPlacementCountRule };\n\n")
	b.WriteString("export interface UIPlacementMountReleased {\n")
	b.WriteString("  readonly visibility: UIPlacementVisibility;\n")
	b.WriteString("  readonly slot?: string;\n")
	b.WriteString("  readonly variant?: string;\n")
	b.WriteString("}\n\n")
	b.WriteString("export interface UIPlacementReleasedEntry {\n")
	b.WriteString("  readonly id: string;\n")
	b.WriteString("  readonly visibility: UIPlacementVisibility;\n")
	b.WriteString("  readonly protected?: true;\n")
	b.WriteString("  readonly slot?: string;\n")
	b.WriteString("  readonly variant?: string;\n")
	b.WriteString("  readonly mounts?: Readonly<Record<string, UIPlacementMountReleased>>;\n")
	b.WriteString("}\n\n")
	b.WriteString("export interface UIPlacementReleasedRegion {\n")
	b.WriteString("  readonly region_id: string;\n")
	b.WriteString("  readonly scope: \"web:compact\" | \"web:regular\";\n")
	b.WriteString("  readonly count_rule: UIPlacementCountRule;\n")
	b.WriteString("  readonly limit?: number;\n")
	b.WriteString("  readonly variant?: string;\n")
	b.WriteString("  readonly entries: readonly UIPlacementReleasedEntry[];\n")
	b.WriteString("}\n\n")
	b.WriteString("export const WEB_UI_PLACEMENTS_RELEASED: Readonly<Record<string, Readonly<Partial<Record<\"web:compact\" | \"web:regular\", UIPlacementReleasedRegion>>>>> = {\n")

	scopes := []assistantwire.UIPlacementScope{"web:compact", "web:regular"}
	byRegion := map[string][]hostReleasedRegion{}
	var regionOrder []string
	for _, hr := range hostRegions(cat, scopes) {
		if _, seen := byRegion[hr.regionID]; !seen {
			regionOrder = append(regionOrder, hr.regionID)
		}
		byRegion[hr.regionID] = append(byRegion[hr.regionID], hr)
	}
	for _, rid := range regionOrder {
		fmt.Fprintf(&b, "  %s: {\n", strconv.Quote(rid))
		for _, hr := range byRegion[rid] {
			fmt.Fprintf(&b, "    %s: {\n", strconv.Quote(hr.scope))
			fmt.Fprintf(&b, "      region_id: %s,\n", strconv.Quote(hr.regionID))
			fmt.Fprintf(&b, "      scope: %s,\n", strconv.Quote(hr.scope))
			fmt.Fprintf(&b, "      count_rule: %s,\n", strconv.Quote(hr.countRule.String()))
			if hr.limit != nil {
				fmt.Fprintf(&b, "      limit: %d,\n", *hr.limit)
			}
			if hr.variant != "" {
				fmt.Fprintf(&b, "      variant: %s,\n", strconv.Quote(hr.variant))
			}
			b.WriteString("      entries: [\n")
			for _, e := range hr.entries {
				fmt.Fprintf(&b, "        { id: %s, visibility: %s", strconv.Quote(e.id), strconv.Quote(string(e.state.visibility)))
				if e.protected {
					b.WriteString(", protected: true")
				}
				if e.state.slot != "" {
					fmt.Fprintf(&b, ", slot: %s", strconv.Quote(e.state.slot.String()))
				}
				if e.state.variant != "" {
					fmt.Fprintf(&b, ", variant: %s", strconv.Quote(e.state.variant.String()))
				}
				if len(e.state.mounts) > 0 {
					b.WriteString(", mounts: { ")
					for i, mk := range sortedMountKeys(e.state.mounts) {
						if i > 0 {
							b.WriteString(", ")
						}
						ms := e.state.mounts[mk]
						fmt.Fprintf(&b, "%s: { visibility: %s", strconv.Quote(mk), strconv.Quote(string(ms.visibility)))
						if ms.slot != "" {
							fmt.Fprintf(&b, ", slot: %s", strconv.Quote(ms.slot.String()))
						}
						if ms.variant != "" {
							fmt.Fprintf(&b, ", variant: %s", strconv.Quote(ms.variant.String()))
						}
						b.WriteString(" }")
					}
					b.WriteString(" }")
				}
				b.WriteString(" },\n")
			}
			b.WriteString("      ],\n")
			b.WriteString("    },\n")
		}
		b.WriteString("  },\n")
	}
	b.WriteString("} as const;\n")
	return []byte(b.String())
}

func kotlinCountRule(rule CountRule) string {
	switch rule {
	case CountRuleOverflow:
		return "UIPlacementCountRule.Overflow"
	case CountRuleContent:
		return "UIPlacementCountRule.Content"
	case CountRuleTruncate:
		return "UIPlacementCountRule.Truncate"
	case CountRuleProtectedTotal:
		return "UIPlacementCountRule.ProtectedTotal"
	default:
		return "UIPlacementCountRule.None"
	}
}

func kotlinVisibility(vis assistantwire.UIPlacementVisibility) string {
	switch vis {
	case pinned:
		return "UIPlacementVisibility.Pinned"
	case more:
		return "UIPlacementVisibility.More"
	default:
		return "UIPlacementVisibility.Hidden"
	}
}

// GenerateAndroidReleased generates UIPlacementsReleasedGen.kt with Android-only released constants.
func GenerateAndroidReleased(cat Catalog) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by server/internal/assistant/uiplacements/uiplacementscatalog. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: cd server && UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate\n\n")
	b.WriteString("package persona.core.moduleapi\n\n")
	b.WriteString("import persona.core.contracts.generated.UIPlacementCountRule\n")
	b.WriteString("import persona.core.contracts.generated.UIPlacementVisibility\n\n")
	b.WriteString("data class UIPlacementReleasedEntry(\n")
	b.WriteString("    val id: String,\n")
	b.WriteString("    val visibility: UIPlacementVisibility,\n")
	b.WriteString("    val protected: Boolean = false,\n")
	b.WriteString("    val slot: String? = null,\n")
	b.WriteString("    val variant: String? = null,\n")
	b.WriteString(")\n\n")
	b.WriteString("data class UIPlacementReleasedRegion(\n")
	b.WriteString("    val regionId: String,\n")
	b.WriteString("    val scope: String,\n")
	b.WriteString("    val countRule: UIPlacementCountRule,\n")
	b.WriteString("    val limit: Int? = null,\n")
	b.WriteString("    val variant: String? = null,\n")
	b.WriteString("    val entries: List<UIPlacementReleasedEntry>,\n")
	b.WriteString(")\n\n")
	b.WriteString("object UIPlacementsReleasedGen {\n")
	b.WriteString("    val regions: Map<String, Map<String, UIPlacementReleasedRegion>> = mapOf(\n")

	scopes := []assistantwire.UIPlacementScope{"android:compact", "android:regular"}
	byRegion := map[string][]hostReleasedRegion{}
	var regionOrder []string
	for _, hr := range hostRegions(cat, scopes) {
		if _, seen := byRegion[hr.regionID]; !seen {
			regionOrder = append(regionOrder, hr.regionID)
		}
		byRegion[hr.regionID] = append(byRegion[hr.regionID], hr)
	}
	for _, rid := range regionOrder {
		fmt.Fprintf(&b, "        %s to mapOf(\n", strconv.Quote(rid))
		for _, hr := range byRegion[rid] {
			fmt.Fprintf(&b, "            %s to UIPlacementReleasedRegion(\n", strconv.Quote(hr.scope))
			fmt.Fprintf(&b, "                regionId = %s,\n", strconv.Quote(hr.regionID))
			fmt.Fprintf(&b, "                scope = %s,\n", strconv.Quote(hr.scope))
			fmt.Fprintf(&b, "                countRule = %s,\n", kotlinCountRule(hr.countRule))
			if hr.limit != nil {
				fmt.Fprintf(&b, "                limit = %d,\n", *hr.limit)
			}
			if hr.variant != "" {
				fmt.Fprintf(&b, "                variant = %s,\n", strconv.Quote(hr.variant))
			}
			b.WriteString("                entries = listOf(\n")
			for _, e := range hr.entries {
				fmt.Fprintf(&b, "                    UIPlacementReleasedEntry(id = %s, visibility = %s", strconv.Quote(e.id), kotlinVisibility(e.state.visibility))
				if e.protected {
					b.WriteString(", protected = true")
				}
				if e.state.slot != "" {
					fmt.Fprintf(&b, ", slot = %s", strconv.Quote(e.state.slot.String()))
				}
				if e.state.variant != "" {
					fmt.Fprintf(&b, ", variant = %s", strconv.Quote(e.state.variant.String()))
				}
				b.WriteString("),\n")
			}
			b.WriteString("                ),\n")
			b.WriteString("            ),\n")
		}
		b.WriteString("        ),\n")
	}
	b.WriteString("    )\n")
	b.WriteString("}\n")
	return []byte(b.String())
}

func swiftCountRule(rule CountRule) string {
	switch rule {
	case CountRuleOverflow:
		return ".overflow"
	case CountRuleContent:
		return ".content"
	case CountRuleTruncate:
		return ".truncate"
	case CountRuleProtectedTotal:
		return ".protectedTotal"
	default:
		return ".none"
	}
}

func swiftVisibility(vis assistantwire.UIPlacementVisibility) string {
	switch vis {
	case pinned:
		return ".pinned"
	case more:
		return ".more"
	default:
		return ".hidden"
	}
}

// GenerateAppleReleased generates UIPlacementsReleasedGen.swift with iOS and macOS released constants.
func GenerateAppleReleased(cat Catalog) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by server/internal/assistant/uiplacements/uiplacementscatalog. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: cd server && UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate\n\n")
	b.WriteString("import PersonaWire\n\n")
	b.WriteString("public struct UIPlacementReleasedEntry: Equatable, Sendable {\n")
	b.WriteString("    public let id: String\n")
	b.WriteString("    public let visibility: UIPlacementVisibility\n")
	b.WriteString("    public let isProtected: Bool\n")
	b.WriteString("    public let slot: String?\n")
	b.WriteString("    public let variant: String?\n\n")
	b.WriteString("    public init(id: String, visibility: UIPlacementVisibility, isProtected: Bool = false, slot: String? = nil, variant: String? = nil) {\n")
	b.WriteString("        self.id = id\n")
	b.WriteString("        self.visibility = visibility\n")
	b.WriteString("        self.isProtected = isProtected\n")
	b.WriteString("        self.slot = slot\n")
	b.WriteString("        self.variant = variant\n")
	b.WriteString("    }\n")
	b.WriteString("}\n\n")
	b.WriteString("public struct UIPlacementReleasedRegion: Equatable, Sendable {\n")
	b.WriteString("    public let regionId: String\n")
	b.WriteString("    public let scope: String\n")
	b.WriteString("    public let countRule: UIPlacementCountRule\n")
	b.WriteString("    public let limit: Int?\n")
	b.WriteString("    public let variant: String?\n")
	b.WriteString("    public let entries: [UIPlacementReleasedEntry]\n\n")
	b.WriteString("    public init(regionId: String, scope: String, countRule: UIPlacementCountRule, limit: Int? = nil, variant: String? = nil, entries: [UIPlacementReleasedEntry]) {\n")
	b.WriteString("        self.regionId = regionId\n")
	b.WriteString("        self.scope = scope\n")
	b.WriteString("        self.countRule = countRule\n")
	b.WriteString("        self.limit = limit\n")
	b.WriteString("        self.variant = variant\n")
	b.WriteString("        self.entries = entries\n")
	b.WriteString("    }\n")
	b.WriteString("}\n\n")
	b.WriteString("public enum UIPlacementsReleasedGen {\n")
	b.WriteString("    public static let regions: [String: [String: UIPlacementReleasedRegion]] = [\n")

	scopes := []assistantwire.UIPlacementScope{"ios:compact", "ios:regular", "macos:regular"}
	byRegion := map[string][]hostReleasedRegion{}
	var regionOrder []string
	for _, hr := range hostRegions(cat, scopes) {
		if _, seen := byRegion[hr.regionID]; !seen {
			regionOrder = append(regionOrder, hr.regionID)
		}
		byRegion[hr.regionID] = append(byRegion[hr.regionID], hr)
	}
	for _, rid := range regionOrder {
		fmt.Fprintf(&b, "        %s: [\n", strconv.Quote(rid))
		for _, hr := range byRegion[rid] {
			fmt.Fprintf(&b, "            %s: UIPlacementReleasedRegion(\n", strconv.Quote(hr.scope))
			fmt.Fprintf(&b, "                regionId: %s,\n", strconv.Quote(hr.regionID))
			fmt.Fprintf(&b, "                scope: %s,\n", strconv.Quote(hr.scope))
			fmt.Fprintf(&b, "                countRule: %s,\n", swiftCountRule(hr.countRule))
			if hr.limit != nil {
				fmt.Fprintf(&b, "                limit: %d,\n", *hr.limit)
			}
			if hr.variant != "" {
				fmt.Fprintf(&b, "                variant: %s,\n", strconv.Quote(hr.variant))
			}
			b.WriteString("                entries: [\n")
			for _, e := range hr.entries {
				fmt.Fprintf(&b, "                    UIPlacementReleasedEntry(id: %s, visibility: %s", strconv.Quote(e.id), swiftVisibility(e.state.visibility))
				if e.protected {
					b.WriteString(", isProtected: true")
				}
				if e.state.slot != "" {
					fmt.Fprintf(&b, ", slot: %s", strconv.Quote(e.state.slot.String()))
				}
				if e.state.variant != "" {
					fmt.Fprintf(&b, ", variant: %s", strconv.Quote(e.state.variant.String()))
				}
				b.WriteString("),\n")
			}
			b.WriteString("                ]\n")
			b.WriteString("            ),\n")
		}
		b.WriteString("        ],\n")
	}
	b.WriteString("    ]\n")
	b.WriteString("}\n")
	return []byte(b.String())
}

// GenerateHarmonyReleased generates harmony/entry/src/main/ets/core/UIPlacementsReleasedGen.ts (ArkTS-safe).
func GenerateHarmonyReleased(cat Catalog) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by server/internal/assistant/uiplacements/uiplacementscatalog. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: cd server && UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate\n\n")
	b.WriteString("import type { UIPlacementCountRule, UIPlacementVisibility } from '../models/UIPlacementsWire';\n\n")
	b.WriteString("export type { UIPlacementCountRule };\n")
	b.WriteString("export type HarmonyPlacementScope = 'harmony:compact' | 'harmony:regular';\n\n")
	b.WriteString("export interface UIPlacementReleasedEntry {\n")
	b.WriteString("  readonly id: string;\n")
	b.WriteString("  readonly visibility: UIPlacementVisibility;\n")
	b.WriteString("  readonly protected?: boolean;\n")
	b.WriteString("  readonly slot?: string;\n")
	b.WriteString("  readonly variant?: string;\n")
	b.WriteString("}\n\n")
	b.WriteString("export interface UIPlacementReleasedRegion {\n")
	b.WriteString("  readonly regionId: string;\n")
	b.WriteString("  readonly scope: HarmonyPlacementScope;\n")
	b.WriteString("  readonly countRule: UIPlacementCountRule;\n")
	b.WriteString("  readonly limit?: number;\n")
	b.WriteString("  readonly variant?: string;\n")
	b.WriteString("  readonly entries: readonly UIPlacementReleasedEntry[];\n")
	b.WriteString("}\n\n")
	b.WriteString("export const HARMONY_UI_PLACEMENTS_RELEASED: readonly UIPlacementReleasedRegion[] = [\n")

	scopes := []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"}
	for _, hr := range hostRegions(cat, scopes) {
		b.WriteString("  {\n")
		fmt.Fprintf(&b, "    regionId: '%s',\n", hr.regionID)
		fmt.Fprintf(&b, "    scope: '%s',\n", hr.scope)
		fmt.Fprintf(&b, "    countRule: '%s',\n", hr.countRule.String())
		if hr.limit != nil {
			fmt.Fprintf(&b, "    limit: %d,\n", *hr.limit)
		}
		if hr.variant != "" {
			fmt.Fprintf(&b, "    variant: '%s',\n", hr.variant)
		}
		b.WriteString("    entries: [\n")
		for _, e := range hr.entries {
			fmt.Fprintf(&b, "      { id: '%s', visibility: '%s'", e.id, e.state.visibility)
			if e.protected {
				b.WriteString(", protected: true")
			}
			if e.state.slot != "" {
				fmt.Fprintf(&b, ", slot: '%s'", e.state.slot.String())
			}
			if e.state.variant != "" {
				fmt.Fprintf(&b, ", variant: '%s'", e.state.variant.String())
			}
			b.WriteString(" },\n")
		}
		b.WriteString("    ],\n")
		b.WriteString("  },\n")
	}
	b.WriteString("];\n\n")
	b.WriteString("export function releasedHarmonyRegion(regionId: string, scope: HarmonyPlacementScope): UIPlacementReleasedRegion | undefined {\n")
	b.WriteString("  return HARMONY_UI_PLACEMENTS_RELEASED.find((item: UIPlacementReleasedRegion) => item.regionId === regionId && item.scope === scope);\n")
	b.WriteString("}\n")
	return []byte(b.String())
}
