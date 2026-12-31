package travel

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var fixed = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

type fixture struct {
	b  *kernel.Base
	sp *kernel.Space
	id string
}

func makeTrip(t *testing.T, zone string) *fixture {
	t.Helper()
	b := &kernel.Base{Format: 1}
	sp, err := templates.Apply(b, "travel", "Weekend", false, fixed)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{b: b, sp: sp}
	f.id = f.add(t, "trip", "Coast", map[string]any{"start": "2026-03-07", "end": "2026-03-10", "budget": 100})
	if zone != "" {
		minutes := 45
		if err := f.open(t).Configure(fixed, Setup{Enabled: true, Zone: &zone, Minutes: &minutes}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fixture) add(t *testing.T, typ, name string, v map[string]any) string {
	t.Helper()
	if typ != "trip" && v["trip"] == nil {
		v["trip"] = f.id
	}
	e, err := f.sp.PutEntity(f.b, kernel.EntityInput{Type: typ, Title: &name, Values: v}, fixed)
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func (f *fixture) edit(t *testing.T, id string, v map[string]any) {
	t.Helper()
	_, err := f.sp.PutEntity(f.b, kernel.EntityInput{ID: id, Values: v}, fixed.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) open(t *testing.T) *Trip {
	t.Helper()
	trip, err := Open(f.sp, f.id)
	if err != nil {
		t.Fatal(err)
	}
	return trip
}

func snapshot(t *testing.T, f *fixture) string {
	t.Helper()
	data, err := json.Marshal(f.b)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLegacyTripsStayUnchangedUntilExplicitSetup(t *testing.T) {
	f := makeTrip(t, "")
	other := f.add(t, "trip", "Second", map[string]any{})
	stop := f.add(t, "plan", "Walk", map[string]any{"date": "2026-03-08", "cost": 10})
	before := snapshot(t, f)
	trip := f.open(t)
	if r := trip.Report(); r.Enabled || r.Totals.DateOnly != 1 || r.Spending.Recorded != "10" || Visible(f.sp, trip.record) {
		t.Fatalf("legacy %+v", r)
	}
	if _, err := trip.Preview("2026-03-12"); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if _, err := trip.Calendar(fixed, 0, ""); err != nil {
		t.Fatal(err)
	}
	if before != snapshot(t, f) {
		t.Fatal("a read changed the legacy trip")
	}
	zone := "America/New_York"
	if err := trip.Configure(fixed, Setup{Enabled: true, Locale: "ja", Zone: &zone}); err != nil {
		t.Fatal(err)
	}
	trip = f.open(t)
	if !Visible(f.sp, trip.record) || Visible(f.sp, kernel.Open(f.sp).Entity(other)) {
		t.Fatal("wrong trip opted in")
	}
	p, _ := lookup(trip.types["plan"], "start_time")
	if p.Name != Label("ja-JP", "field.start_time") {
		t.Fatal(p)
	}
	f.edit(t, stop, map[string]any{"start_time": "10:00", "end_time": "12:00"})
	for _, enabled := range []bool{false, true, true} {
		if err := f.open(t).Configure(fixed, Setup{Enabled: enabled, Locale: "en"}); err != nil {
			t.Fatal(err)
		}
		trip = f.open(t)
		p2, _ := lookup(trip.types["plan"], "start_time")
		if p2.Name != p.Name || trip.Enabled() != enabled || trip.Report().Plans[0].Duration != 120 {
			t.Fatal("setup lost data or renamed a field")
		}
	}
}

func TestIncompatibleCustomSchemaRefusesSetup(t *testing.T) {
	for _, mode := range []string{"partial", "wrong kind", "unit", "many", "full"} {
		t.Run(mode, func(t *testing.T) {
			f := makeTrip(t, "")
			typ := *f.open(t).types["plan"]
			typ.Props = slices.Clone(typ.Props)
			switch mode {
			case "partial":
				typ.Props = append(typ.Props, kernel.Prop{Key: "end_time", Name: "Personal", Kind: kernel.KindText})
			case "wrong kind":
				typ.Props = append(typ.Props, kernel.Prop{Key: "start_zone", Name: "Personal", Kind: kernel.KindNumber})
			case "unit":
				for i, p := range typ.Props {
					if p.Key == "cost" {
						typ.Props[i].Unit = "credits"
					}
				}
			case "many":
				typ.Props[0].Many = true
			case "full":
				for len(typ.Props) < kernel.MaxProps {
					key := fmt.Sprintf("extra_%d", len(typ.Props))
					typ.Props = append(typ.Props, kernel.Prop{Key: key, Name: key, Kind: kernel.KindText})
				}
			}
			if err := f.sp.PutType(typ, fixed); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, f)
			trip, err := Open(f.sp, f.id)
			if err == nil {
				err = trip.Configure(fixed, Setup{Enabled: true})
			}
			if err == nil || before != snapshot(t, f) {
				t.Fatal("custom data was silently accepted or changed")
			}
		})
	}
}

func TestWallTimeResolution(t *testing.T) {
	cases := []struct {
		date, clock, zone, utc string
		problem                Problem
	}{
		{"2026-03-08", "02:15", "America/New_York", "", MissingClock},
		{"2026-11-01", "01:15", "America/New_York", "", AmbiguousClock},
		{"2026-11-01", "01:15-04:00", "America/New_York", "05:15", ""},
		{"2026-11-01", "01:15-05:00", "America/New_York", "06:15", ""},
		{"2026-11-01", "01:15-03:00", "America/New_York", "", BadOffset},
		{"2026-04-05", "01:50", "Australia/Lord_Howe", "", AmbiguousClock},
		{"2026-10-04", "02:15", "Australia/Lord_Howe", "", MissingClock},
		{"2011-12-30", "09:30", "Pacific/Apia", "", MissingClock},
		{"2026-03-08", "10:45", "Asia/Kathmandu", "05:00", ""},
		{"2026-03-08", "09:00", "UTC", "09:00", ""},
		{"2026-03-08", "9:00", "UTC", "", BadClock},
		{"2026-03-08", "24:00", "UTC", "", BadClock},
		{"2026-03-08", "09:00", "", "", MissingZone},
		{"2026-03-08", "09:00", "Local", "", BadZone},
		{"2026-03-08", "09:00", "../../zoneinfo", "", BadZone},
		{"2026-03-08", "09:00", "Nowhere/Here", "", BadZone},
	}
	locations := zones{}
	for _, tt := range cases {
		got, problem := locations.instant(tt.date, tt.clock, tt.zone)
		if problem != tt.problem || problem == "" && got.UTC().Format("15:04") != tt.utc {
			t.Errorf("%+v got %v (%s)", tt, got.UTC(), problem)
		}
	}
}

func TestCrossZoneConnectionsAndParallelStays(t *testing.T) {
	f := makeTrip(t, "Asia/Tokyo")
	add := func(title, day, start, end string, extra map[string]any) {
		v := map[string]any{"date": day, "start_time": start, "end_time": end}
		for k, value := range extra {
			v[k] = value
		}
		f.add(t, "plan", title, v)
	}
	add("Across the Pacific", "2026-03-08", "18:00", "10:00", map[string]any{"end_zone": "America/Los_Angeles"})
	add("Airport train", "2026-03-08", "10:30", "11:10", map[string]any{"start_zone": "America/Los_Angeles"})
	add("Hotel", "2026-03-08", "11:15", "09:00", map[string]any{"start_zone": "America/Los_Angeles", "end_date": "2026-03-10", "allow_overlap": true})
	add("Arrival tour", "2026-03-08", "11:55", "14:00", map[string]any{"start_zone": "America/Los_Angeles"})
	add("Museum", "2026-03-08", "12:00", "12:30", map[string]any{"start_zone": "America/Los_Angeles"})
	add("Market", "2026-03-08", "13:00", "14:30", map[string]any{"start_zone": "America/Los_Angeles"})
	add("Late train", "2026-03-10", "22:30", "00:25", map[string]any{"end_date": "2026-03-11"})
	r := f.open(t).Report()
	if r.Totals != (Totals{Plans: 7, Tight: 1, Overlaps: 2, Outside: 1}) {
		t.Fatalf("counts %+v", r.Totals)
	}
	if r.Plans[0].Title != "Across the Pacific" || r.Plans[1].Title != "Airport train" {
		t.Fatal("sorted cross-zone departure clocks instead of instants")
	}
	for _, p := range r.Plans {
		switch p.Title {
		case "Across the Pacific":
			if p.Duration != 480 || p.Connection != nil {
				t.Error(p)
			}
		case "Airport train":
			if c := p.Connection; c == nil || c.Minutes != 30 || c.Problem != Tight {
				t.Errorf("airport %+v", c)
			}
		case "Arrival tour":
			if c := p.Connection; c == nil || c.Minutes != 45 || c.Problem != "" {
				t.Errorf("boundary %+v", c)
			}
		case "Market":
			if c := p.Connection; c == nil || c.AfterTitle != "Arrival tour" || c.Minutes != -60 {
				t.Errorf("nested %+v", c)
			}
		case "Museum":
			if c := p.Connection; c == nil || c.OverlapMinutes != 30 {
				t.Errorf("nested overlap %+v", c)
			}
		case "Hotel":
			if p.Connection != nil || p.NeedsReview() {
				t.Error(p)
			}
		case "Late train":
			if !p.Outside || p.Duration != 115 {
				t.Error(p)
			}
		}
	}
}

func TestAmountsMissingDatesAndPacking(t *testing.T) {
	f := makeTrip(t, "UTC")
	other := f.add(t, "trip", "Unrelated", map[string]any{})
	f.add(t, "plan", "Outside", map[string]any{"trip": other, "cost": 500})
	f.add(t, "pack", "Unrelated", map[string]any{"trip": other, "packed": true})
	f.add(t, "plan", "Date only", map[string]any{"date": "2026-03-07", "cost": 0.1})
	f.add(t, "plan", "Undated", map[string]any{"cost": 0.2})
	f.add(t, "plan", "Free", map[string]any{"date": "2026-03-07", "cost": 0})
	f.add(t, "plan", "Incomplete", map[string]any{"date": "2026-03-07", "start_time": "09:00"})
	f.add(t, "plan", "Missing end date", map[string]any{"date": "2026-03-08", "start_time": "23:00", "end_time": "01:30", "cost": -0.01})
	f.add(t, "pack", "Cable", map[string]any{"packed": true})
	f.add(t, "pack", "Adapter", map[string]any{})
	r := f.open(t).Report()
	if r.Totals != (Totals{Plans: 5, DateOnly: 2, Undated: 1, InvalidTimes: 2, Packed: 1, Bags: 2, Unpacked: 1}) {
		t.Fatal(r.Totals)
	}
	if r.Plans[0].TimeProblem != Incomplete || r.Plans[3].TimeProblem != Backwards || r.Plans[4].TimeProblem != Undated {
		t.Fatal(r.Plans)
	}
	s := r.Spending
	if s.Recorded != "0.29" || s.Remaining != "99.71" || s.Priced != 4 || s.Unpriced != 1 || s.Over {
		t.Fatal(s)
	}
	f.edit(t, f.id, map[string]any{"budget": 0})
	s = f.open(t).Report().Spending
	if !s.Over || s.Remaining != "-0.29" {
		t.Fatal(s)
	}
	f.edit(t, f.id, map[string]any{"budget": nil})
	if s = f.open(t).Report().Spending; s.Remaining != "" || s.Over {
		t.Fatal(s)
	}
}

func TestTravelLocales(t *testing.T) {
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		if len(labels[language]) != len(labels["en"]) {
			t.Fatal(language)
		}
		for key, value := range labels["en"] {
			got := Label(language, key)
			if strings.TrimSpace(got) == "" || strings.Count(got, "%") != strings.Count(value, "%") {
				t.Errorf("%s %s: %q", language, key, got)
			}
		}
		for _, fields := range timeFields {
			for _, f := range fields {
				if Label(language, "field."+f.key) == "" {
					t.Error(f.key)
				}
			}
		}
	}
	if Label("zh_CN", "title") != Label("zh-Hans", "title") || Label("fr", "title") != Label("en", "title") {
		t.Fatal("locale fallback")
	}
}
