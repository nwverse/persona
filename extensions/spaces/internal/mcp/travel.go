package mcp

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// The trip ID is globally unique in a base. No display name, active space
// fallback or model-provided list of children can redirect an operation.
func tripFor(b *kernel.Base, id string) (*travel.Trip, error) {
	sp, e, err := b.Find(id)
	if err != nil || e.Type != "trip" {
		return nil, travel.ErrTrip
	}
	return travel.Open(sp, id)
}

func tripID() map[string]any   { return str("Exact trip record ID from query.") }
func newStart() map[string]any { return str("New local departure date in YYYY-MM-DD.") }
func revision() map[string]any {
	return str("The revision returned by trip_report. Required when continuing a page.")
}
func offset() map[string]any {
	return map[string]any{"type": "integer", "minimum": 0, "description": "Use the previous next_offset. Start at zero."}
}

type tripPage struct {
	ID       string `json:"trip_id"`
	Revision string `json:"revision"`
	Offset   int    `json:"offset"`
}

const pageSize = 20

func (p tripPage) bounds(n int, current string) (int, int, int, error) {
	if p.Offset < 0 || p.Offset > 0 && (p.Offset >= n || p.Revision == "") {
		return 0, 0, 0, travel.ErrPage
	}
	if current == "" || p.Revision != "" && p.Revision != current {
		return 0, 0, 0, travel.ErrStale
	}
	end := min(p.Offset+pageSize, n)
	next := 0
	if end < n {
		next = end
	}
	return p.Offset, end, next, nil
}

func reportInput() map[string]any {
	return object(map[string]any{
		"trip_id": tripID(), "offset": offset(), "revision": revision(),
		"section": map[string]any{"type": "string", "enum": []string{"plans", "review", "packing", "unpacked"},
			"description": "Defaults to plans. Review shows undated, invalid, out-of-range and conflicting stops."},
	}, "trip_id")
}

type reportResult struct {
	travel.Summary
	Revision string        `json:"revision"`
	Section  string        `json:"section"`
	Matches  int           `json:"matches"`
	Next     int           `json:"next_offset,omitempty"`
	Plans    []travel.Plan `json:"plans,omitempty"`
	Bags     []travel.Bag  `json:"packing,omitempty"`
}

func runReport(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var a struct {
		tripPage
		Section string `json:"section"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	r := t.Report()
	out := reportResult{Summary: r.Summary, Revision: t.Revision(), Section: a.Section}
	switch a.Section {
	case "", "plans", "review":
		if a.Section == "" {
			out.Section = "plans"
		}
		if a.Section == "review" {
			r.Plans = slices.DeleteFunc(r.Plans, func(p travel.Plan) bool { return !p.NeedsReview() })
		}
		out.Matches = len(r.Plans)
		first, end, next, err := a.bounds(out.Matches, out.Revision)
		if err != nil {
			return nil, err
		}
		out.Plans, out.Next = r.Plans[first:end], next
	case "packing", "unpacked":
		if a.Section == "unpacked" {
			r.Bags = slices.DeleteFunc(r.Bags, func(item travel.Bag) bool { return item.Packed })
		}
		out.Matches = len(r.Bags)
		first, end, next, err := a.bounds(out.Matches, out.Revision)
		if err != nil {
			return nil, err
		}
		out.Bags, out.Next = r.Bags[first:end], next
	default:
		return nil, errors.New("Choose plans, review, packing or unpacked.")
	}
	return out, nil
}

func calendarInput() map[string]any {
	return object(map[string]any{"trip_id": tripID(), "offset": offset(), "revision": revision()}, "trip_id")
}

func runCalendar(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a tripPage
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	return t.Calendar(now, a.Offset, a.Revision)
}

func setupInput() map[string]any {
	return object(map[string]any{
		"trip_id": tripID(), "revision": revision(),
		"enabled":        map[string]any{"type": "boolean", "description": "Enable the itinerary or hide it while keeping all saved times."},
		"trip_zone":      str("Optional IANA time zone, for example Europe/Paris. Empty clears the default."),
		"connection_min": map[string]any{"type": "integer", "minimum": 0, "maximum": 1440, "description": "Minimum minutes between timed plans. Zero checks overlaps only."},
		"locale":         map[string]any{"type": "string", "enum": []string{"en", "zh-Hans", "ja"}, "description": "Initial names of the new fields. Existing names are kept."},
	}, "trip_id", "revision", "enabled")
}

func runSetup(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a struct {
		ID       string  `json:"trip_id"`
		Revision string  `json:"revision"`
		Enabled  *bool   `json:"enabled"`
		Zone     *string `json:"trip_zone"`
		Minutes  *int    `json:"connection_min"`
		Locale   string  `json:"locale"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Enabled == nil {
		return nil, errors.New("Choose whether to enable the itinerary.")
	}
	if !slices.Contains([]string{"", "en", "zh-Hans", "ja"}, a.Locale) {
		return nil, errors.New("Choose en, zh-Hans or ja.")
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	if a.Revision == "" || a.Revision != t.Revision() {
		return nil, travel.ErrStale
	}
	if err := t.Configure(now, travel.Setup{Enabled: *a.Enabled, Zone: a.Zone, Minutes: a.Minutes, Locale: a.Locale}); err != nil {
		return nil, err
	}
	updated, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	return struct {
		travel.Summary
		Revision string `json:"revision"`
	}{updated.Report().Summary, updated.Revision()}, nil
}

func previewInput() map[string]any {
	return object(map[string]any{"trip_id": tripID(), "new_start": newStart(), "offset": offset(), "revision": revision()}, "trip_id", "new_start")
}

func runPreview(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var a struct {
		tripPage
		Start string `json:"new_start"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	shift, err := t.Preview(a.Start)
	if err != nil {
		return nil, err
	}
	rev := t.Revision()
	first, end, next, err := a.bounds(len(shift.Plans), rev)
	if err != nil {
		return nil, err
	}
	return struct {
		travel.Shift
		Revision string        `json:"revision"`
		Next     int           `json:"next_offset,omitempty"`
		Proposed []travel.Plan `json:"proposed_plans"`
	}{shift, rev, next, shift.Plans[first:end]}, nil
}

func shiftInput() map[string]any {
	return object(map[string]any{
		"trip_id": tripID(), "new_start": newStart(),
		"preview": str("Exact preview value for this date from trip_preview, or undo_preview from the last successful move."),
	}, "trip_id", "new_start", "preview")
}

func runShift(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a struct {
		ID      string `json:"trip_id"`
		Start   string `json:"new_start"`
		Preview string `json:"preview"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	t, err := tripFor(b, a.ID)
	if err != nil {
		return nil, err
	}
	return t.Apply(now, a.Start, a.Preview)
}
