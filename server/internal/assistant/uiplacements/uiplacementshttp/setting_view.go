package uiplacementshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Project a fully adopted catalog separately. The accepted baseline may predate most controls.
func recommended(state w.UIPlacementState) ([]w.UIPlacementBucket, error) {
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, state.Layout.Owner, state.Layout.Revision, state.Recommendation.Baseline)
	if err != nil {
		return nil, err
	}
	row.EntryPresentation = true
	full, err := uiplacementsadapt.Read(row, state.Recommendation)
	return full.Effective, err
}

func hosted(b w.UIPlacementBucket) []w.UIPlacementEntry {
	host, _, specific := strings.Cut(b.Scope.String(), ":")
	var entries []w.UIPlacementEntry
	for _, e := range b.Entries {
		if e.Binding != nil && len(e.Binding.Hosts) > 0 && (!specific || slices.Contains(e.Binding.Hosts, host)) {
			e.Binding = nil
			entries = append(entries, e)
		}
	}
	return entries
}

func region(b w.UIPlacementBucket) w.UIPlacementTarget {
	return w.UIPlacementTarget{Scope: b.Scope, RegionID: b.RegionID}
}

func indexBuckets(buckets []w.UIPlacementBucket) map[w.UIPlacementTarget]w.UIPlacementBucket {
	index := make(map[w.UIPlacementTarget]w.UIPlacementBucket, len(buckets))
	for _, b := range buckets {
		b.Entries = hosted(b)
		index[region(b)] = b
	}
	return index
}

// layoutSurface is one projected surface group: the effective and recommended
// rows for every entry sharing the same projection across locations (scopes).
type layoutSurface struct {
	Locations        []w.UIPlacementScope   `json:"locations"`
	Recommended      [][]any                `json:"recommended"`
	Effective        [][]any                `json:"effective"`
	Limit            *int                   `json:"limit,omitempty"`
	RecommendedLimit *int                   `json:"recommended_limit,omitempty"`
	Indent           *w.UIPlacementIndent   `json:"indent,omitempty"`
	Variant          w.UIPlacementVariantID `json:"variant,omitempty"`
}

type layoutProjection struct {
	surfaces      map[w.UIPlacementRegionID][]*layoutSurface
	entryChoices  []w.UIPlacementEntryChoices
	indentChoices []w.UIPlacementIndentChoices
}

const layoutFormatText = "Entries in display order: [id, visibility, slot?, variant?]. Use a location as scope and the surface key as region_id. Recommended entries absent from effective are adopted on first edit. Use set_indent with scope, region_id (no id) and indent for regions listed in indent_choices."

// projectLayout builds the full catalog projection. Array order is display order.
func (s Setting) projectLayout(ctx context.Context) (*layoutProjection, error) {
	state, _, _, _, _, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	// s.read already reconciled the canonical fold (before takeover) or derived timeline fold (after takeover).
	if s.bots.now() {
		showBots(&state)
	}
	defaults, err := recommended(state)
	if err != nil {
		return nil, err
	}
	current := indexBuckets(state.Effective)
	rows := func(entries []w.UIPlacementEntry) [][]any {
		result := make([][]any, 0, len(entries))
		for _, e := range entries {
			row := []any{e.ID, e.Visibility}
			if e.Slot != "" || e.Variant != "" {
				row = append(row, e.Slot, e.Variant)
			}
			result = append(result, row)
		}
		return result
	}
	indentTargets := make(map[w.UIPlacementTarget]bool, len(state.Recommendation.IndentChoices))
	for _, choice := range state.Recommendation.IndentChoices {
		indentTargets[w.UIPlacementTarget{Scope: choice.Scope, RegionID: choice.RegionID}] = true
	}
	surfaces := map[w.UIPlacementRegionID][]*layoutSurface{}
	seen := map[string]*layoutSurface{}
	for _, b := range defaults {
		entries := hosted(b)
		if len(entries) == 0 && !indentTargets[region(b)] {
			continue
		}
		active := current[region(b)]
		group := &layoutSurface{Recommended: rows(entries), Effective: rows(active.Entries), Limit: active.Limit, RecommendedLimit: b.Limit, Indent: active.Indent, Variant: active.Variant}
		encoded, _ := json.Marshal(group)
		key := b.RegionID.String() + string(encoded)
		if old := seen[key]; old != nil {
			old.Locations = append(old.Locations, b.Scope)
			continue
		}
		group.Locations = []w.UIPlacementScope{b.Scope}
		seen[key] = group
		surfaces[b.RegionID] = append(surfaces[b.RegionID], group)
	}
	return &layoutProjection{
		surfaces:      surfaces,
		entryChoices:  state.Recommendation.EntryChoices,
		indentChoices: state.Recommendation.IndentChoices,
	}, nil
}

func layoutEnvelope(p *layoutProjection) map[string]any {
	return map[string]any{
		"format":   layoutFormatText,
		"surfaces": p.surfaces, "entry_choices": p.entryChoices,
		"indent_choices":  p.indentChoices,
		"default_choices": map[string]any{"visibilities": w.UIPlacementVisibilities},
	}
}

// Get returns the catalog, narrowed when the assistant root attached a get
// selector through the shared settings input context.
func (s Setting) Get(ctx context.Context) (string, error) {
	return s.GetScoped(ctx, w.PersonaSettingsGetInput(ctx))
}

// getFull marshals the complete, unfiltered catalog.
func (s Setting) getFull(ctx context.Context) (string, error) {
	projection, err := s.projectLayout(ctx)
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(layoutEnvelope(projection))
	return string(out), err
}

// placementGetSelector is the opt-in exact filter for a persona_settings get of
// appearance.ui_placements. Every non-empty field must match; omitted fields are
// not constrained. It only narrows the catalog: a selection with no match returns
// an error, never the unfiltered catalog.
type placementGetSelector struct {
	Scope    string `json:"scope,omitempty"`
	RegionID string `json:"region_id,omitempty"`
	ID       string `json:"id,omitempty"`
}

var errPlacementSelector = errors.New(`use get with value {"scope":...,"region_id":...,"id":...} using exact identifiers from the layout catalog; omit value for the full catalog`)

// parsePlacementGetSelector strictly decodes the get filter. Absent or null value
// means the full read; a present but empty object is rejected.
func parsePlacementGetSelector(raw json.RawMessage) (placementGetSelector, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return placementGetSelector{}, false, nil
	}
	var sel placementGetSelector
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sel); err != nil {
		return placementGetSelector{}, false, errPlacementSelector
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return placementGetSelector{}, false, errPlacementSelector
	}
	sel.Scope = strings.TrimSpace(sel.Scope)
	sel.RegionID = strings.TrimSpace(sel.RegionID)
	sel.ID = strings.TrimSpace(sel.ID)
	if sel.Scope == "" && sel.RegionID == "" && sel.ID == "" {
		return placementGetSelector{}, false, errPlacementSelector
	}
	return sel, true, nil
}

// GetScoped returns the catalog narrowed by an exact selector. The projection is
// the same one Get returns, filtered before marshaling, so byte paging applies
// to the smaller JSON. An ambiguous selection (for example a region with several
// surface groups) keeps every matching group; each group's locations and rows
// distinguish them.
func (s Setting) GetScoped(ctx context.Context, raw json.RawMessage) (string, error) {
	sel, filtered, err := parsePlacementGetSelector(raw)
	if err != nil {
		return "", err
	}
	if !filtered {
		return s.getFull(ctx)
	}
	projection, err := s.projectLayout(ctx)
	if err != nil {
		return "", err
	}
	scoped := filterLayoutProjection(projection, sel)
	if len(scoped.surfaces) == 0 {
		return "", fmt.Errorf("no appearance.ui_placements catalog entry matches %s; use exact scope/region_id/id from a prior get, or omit value for the full catalog", describePlacementSelector(sel))
	}
	out, err := json.Marshal(layoutEnvelope(scoped))
	return string(out), err
}

func describePlacementSelector(sel placementGetSelector) string {
	parts := make([]string, 0, 3)
	if sel.Scope != "" {
		parts = append(parts, "scope="+sel.Scope)
	}
	if sel.RegionID != "" {
		parts = append(parts, "region_id="+sel.RegionID)
	}
	if sel.ID != "" {
		parts = append(parts, "id="+sel.ID)
	}
	return strings.Join(parts, ", ")
}

// placementScopeLayers mirrors the domain Scope.layers inheritance order for
// the wire scopes this read filters on: global → form factor → client. Keep
// the grammar in sync with server/internal/assistant/uiplacements/values.go.
// An unrecognized scope applies only to itself.
func placementScopeLayers(raw string) []string {
	switch raw {
	case "global":
		return []string{"global"}
	case "compact", "regular":
		return []string{"global", raw}
	}
	client, formFactor, ok := strings.Cut(raw, ":")
	if ok && client != "" && (formFactor == "compact" || formFactor == "regular") {
		return []string{"global", formFactor, raw}
	}
	return []string{raw}
}

func filterLayoutRows(rows [][]any, id string) [][]any {
	var kept [][]any
	for _, row := range rows {
		// Rows hold named wire types (UIPlacementID); compare their string form.
		if len(row) > 0 && fmt.Sprint(row[0]) == id {
			kept = append(kept, row)
		}
	}
	return kept
}

func filterLayoutProjection(p *layoutProjection, sel placementGetSelector) *layoutProjection {
	out := &layoutProjection{surfaces: map[w.UIPlacementRegionID][]*layoutSurface{}}
	// Edit validation merges choices from the scope's inheritance layers
	// (global, form factor, client), so a scope selector keeps ancestor choices
	// rather than only rows declared at the exact scope.
	var choiceScopes map[string]bool
	if sel.Scope != "" {
		choiceScopes = make(map[string]bool)
		for _, layer := range placementScopeLayers(sel.Scope) {
			choiceScopes[layer] = true
		}
	}
	for regionID, groups := range p.surfaces {
		if sel.RegionID != "" && regionID.String() != sel.RegionID {
			continue
		}
		for _, group := range groups {
			if sel.Scope != "" && !slices.Contains(group.Locations, w.UIPlacementScope(sel.Scope)) {
				continue
			}
			if sel.ID != "" {
				group.Recommended = filterLayoutRows(group.Recommended, sel.ID)
				group.Effective = filterLayoutRows(group.Effective, sel.ID)
				if len(group.Recommended) == 0 && len(group.Effective) == 0 {
					continue
				}
			}
			out.surfaces[regionID] = append(out.surfaces[regionID], group)
		}
	}
	for _, choice := range p.entryChoices {
		if choiceScopes != nil && !choiceScopes[choice.Scope.String()] {
			continue
		}
		if sel.RegionID != "" && choice.RegionID.String() != sel.RegionID {
			continue
		}
		if sel.ID != "" && choice.ID.String() != sel.ID {
			continue
		}
		out.entryChoices = append(out.entryChoices, choice)
	}
	for _, choice := range p.indentChoices {
		if sel.Scope != "" && choice.Scope.String() != sel.Scope {
			continue
		}
		if sel.RegionID != "" && choice.RegionID.String() != sel.RegionID {
			continue
		}
		out.indentChoices = append(out.indentChoices, choice)
	}
	return out
}
