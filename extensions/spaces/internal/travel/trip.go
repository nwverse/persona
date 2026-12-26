// Package travel projects one trip and its direct plan and packing records.
// It never owns a second copy of a space. Reads and edits run in the caller's
// storage callback, including the final check of a proposed date change.
package travel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var (
	ErrTrip     = errors.New("Choose a trip in a travel space.")
	ErrShape    = errors.New("The travel fields have changed. Check the trip, plan and packing definitions.")
	ErrFields   = errors.New("The extra time fields would conflict with this space. Its definitions were left unchanged.")
	ErrDisabled = errors.New("Turn on the itinerary for this trip first.")
	ErrStale    = errors.New("The trip has changed. Review the latest version before trying again.")
	ErrItem     = errors.New("This packing item no longer belongs to the trip.")
	ErrOptions  = errors.New("Use a named time zone and a whole connection time from 0 to 1440 minutes.")
)

// Trip points into a single, validated snapshot. Never keep it across a write.
type Trip struct {
	space    *kernel.Space
	record   *kernel.Entity
	plans    []*kernel.Entity
	bags     []*kernel.Entity
	types    map[string]*kernel.Type
	unit     string
	extended bool
}

type field struct{ key, kind string }

var baseFields = map[string][]field{
	"trip": {{"start", kernel.KindDate}, {"end", kernel.KindDate}, {"budget", kernel.KindNumber}},
	"plan": {{"trip", kernel.KindRelation}, {"date", kernel.KindDate}, {"cost", kernel.KindNumber}},
	"pack": {{"trip", kernel.KindRelation}, {"packed", kernel.KindBoolean}},
}

// Only the owner-requested setup adds fields. A partial match could be a
// custom template. Never appropriate or replace any of its definitions.
var timeFields = map[string][]field{
	"trip": {{"show_itinerary", kernel.KindBoolean}, {"trip_zone", kernel.KindText}, {"connection_min", kernel.KindNumber}},
	"plan": {{"start_time", kernel.KindText}, {"start_zone", kernel.KindText}, {"end_date", kernel.KindDate},
		{"end_time", kernel.KindText}, {"end_zone", kernel.KindText}, {"allow_overlap", kernel.KindBoolean}},
}

func lookup(t *kernel.Type, key string) (kernel.Prop, bool) {
	for _, p := range t.Props {
		if p.Key == key {
			return p, true
		}
	}
	return kernel.Prop{}, false
}

func shapes(sp *kernel.Space) (map[string]*kernel.Type, bool, string, error) {
	types := make(map[string]*kernel.Type)
	for _, t := range sp.Types {
		if t != nil && baseFields[t.Key] != nil {
			types[t.Key] = t
		}
	}
	for k, fields := range baseFields {
		t := types[k]
		if t == nil {
			return nil, false, "", ErrShape
		}
		for _, f := range fields {
			p, ok := lookup(t, f.key)
			if !ok || p.Kind != f.kind || (f.key == "trip" && (p.Target != "trip" || p.Many)) {
				return nil, false, "", ErrShape
			}
		}
	}
	// Keep group counts bounded by the template's enumeration. Free-form
	// categories could otherwise turn every stop into a separate subtotal.
	for _, kind := range []string{"plan", "pack"} {
		if field, ok := lookup(types[kind], "kind"); ok && field.Kind != kernel.KindEnum {
			return nil, false, "", ErrShape
		}
	}
	budget, _ := lookup(types["trip"], "budget")
	cost, _ := lookup(types["plan"], "cost")
	if budget.Unit != cost.Unit {
		return nil, false, "", ErrShape
	}
	found, total := 0, 0
	for k, fields := range timeFields {
		for _, f := range fields {
			total++
			if p, ok := lookup(types[k], f.key); ok {
				if p.Kind != f.kind {
					return nil, false, "", ErrFields
				}
				found++
			}
		}
	}
	if found != 0 && found != total {
		return nil, false, "", ErrFields
	}
	return types, found == total, cost.Unit, nil
}

// Visible is deliberately cheap for the common case of an ordinary entry.
func Visible(sp *kernel.Space, e *kernel.Entity) bool {
	if e == nil || e.Type != "trip" || e.Values["show_itinerary"] != true {
		return false
	}
	_, ready, _, err := shapes(sp)
	return err == nil && ready
}

func Open(sp *kernel.Space, id string) (*Trip, error) {
	types, ready, unit, err := shapes(sp)
	if err != nil {
		return nil, err
	}
	t := &Trip{space: sp, types: types, extended: ready, unit: unit}
	for _, e := range sp.Entities {
		if e == nil {
			continue
		}
		if e.Type == "trip" && e.ID == id {
			t.record = e
			continue
		}
		if e.Type != "plan" && e.Type != "pack" {
			continue
		}
		links, _ := e.Values["trip"].([]string)
		if len(links) != 1 || links[0] != id {
			continue
		}
		if e.Type == "plan" {
			t.plans = append(t.plans, e)
		} else {
			t.bags = append(t.bags, e)
		}
	}
	if t.record == nil {
		return nil, ErrTrip
	}
	return t, nil
}

func (t *Trip) Enabled() bool { return t.extended && t.record.Values["show_itinerary"] == true }

func text(e *kernel.Entity, key string) string {
	v, _ := e.Values[key].(string)
	return v
}

// A revision is a comparison guard, never authorization. Include definitions,
// membership, names and updated times. An edit to a different trip is harmless.
func digest(parts ...any) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, part := range parts {
		// Spaces accepts only canonical JSON values. Fail closed on an
		// invalid snapshot instead of returning a partial fingerprint.
		if err := enc.Encode(part); err != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (t *Trip) Revision() string {
	return digest(t.space.ID, t.types, t.record, t.plans, t.bags)
}

// Setup configures a single trip. Field names are owner-editable data once
// installed, so later requests leave the chosen language and custom names alone.
type Setup struct {
	Enabled bool
	Zone    *string
	Minutes *int
	Locale  string
}

func (t *Trip) Configure(now time.Time, cfg Setup) error {
	if !cfg.Enabled && (cfg.Zone != nil || cfg.Minutes != nil) {
		return ErrOptions
	}
	if cfg.Zone != nil && *cfg.Zone != "" {
		if _, ok := zone(*cfg.Zone); !ok {
			return ErrOptions
		}
	}
	if cfg.Minutes != nil && (*cfg.Minutes < 0 || *cfg.Minutes > maxBuffer) {
		return ErrOptions
	}
	if !cfg.Enabled && !t.Enabled() {
		return nil
	}
	next := *t.space
	if !t.extended {
		for _, k := range []string{"trip", "plan"} {
			typ := *t.types[k]
			typ.Props = slices.Clone(typ.Props)
			for _, f := range timeFields[k] {
				typ.Props = append(typ.Props, kernel.Prop{Key: f.key, Kind: f.kind, Name: Label(cfg.Locale, "field."+f.key)})
			}
			if err := next.PutType(typ, now); err != nil {
				return ErrFields
			}
		}
	}
	values := map[string]any{"show_itinerary": cfg.Enabled}
	if cfg.Zone != nil {
		values["trip_zone"] = *cfg.Zone
	}
	if cfg.Minutes != nil {
		values["connection_min"] = *cfg.Minutes
	}
	if _, err := next.PutEntity(nil, kernel.EntityInput{ID: t.record.ID, Values: values}, now); err != nil {
		return err
	}
	*t.space = next
	return nil
}

type Bag struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Kind     string `json:"kind,omitempty"`
	Packed   bool   `json:"packed"`
	Revision string `json:"revision"`
}

func (t *Trip) bag(e *kernel.Entity) Bag {
	return Bag{ID: e.ID, Title: e.Title, Kind: text(e, "kind"), Packed: e.Values["packed"] == true,
		Revision: digest(t.space.ID, t.record.ID, e)}
}

// SetPacked is an explicit set, never a toggle. Retrying the same tap cannot
// reverse it. A stale page cannot check off a replaced or reassigned item.
func (t *Trip) SetPacked(now time.Time, id, revision string, packed bool) error {
	if !t.Enabled() {
		return ErrDisabled
	}
	for _, e := range t.bags {
		if e.ID != id {
			continue
		}
		item := t.bag(e)
		if revision == "" || item.Revision != revision {
			return ErrStale
		}
		if item.Packed == packed {
			return nil
		}
		_, err := t.space.PutEntity(nil, kernel.EntityInput{ID: e.ID, Values: map[string]any{"packed": packed}}, now)
		return err
	}
	return ErrItem
}
