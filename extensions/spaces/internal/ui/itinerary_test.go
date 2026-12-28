package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func travelStore(t *testing.T, extra int) (*App, state) {
	t.Helper()
	st := storeWith(t, false, "travel")
	var s state
	err := st.Update(func(b *kernel.Base, _ time.Time) error {
		sp := b.Spaces[0]
		add := func(typ, name string, fields map[string]any) string {
			if typ != "trip" {
				fields["trip"] = s.E
			}
			e, err := sp.PutEntity(b, kernel.EntityInput{Type: typ, Title: &name, Values: fields}, testNow)
			if err != nil {
				t.Fatal(err)
			}
			return e.ID
		}
		s.S = sp.ID
		s.E = add("trip", "London to Paris", map[string]any{"dest": "Paris", "budget": 3200, "start": "2027-05-08", "end": "2027-05-10"})
		add("plan", "Morning train", map[string]any{"date": "2027-05-08", "cost": 960, "place": "St Pancras"})
		add("plan", "Lunch by the canal", map[string]any{"date": "2027-05-08", "place": "Quai de Valmy"})
		add("plan", "Gallery visit", map[string]any{"date": "2027-05-08", "cost": 125})
		add("plan", "Hotel", map[string]any{"date": "2027-05-08", "cost": 1600})
		add("plan", "Sunday market", map[string]any{"date": "2027-05-09", "cost": 0})
		add("plan", "Riverside walk", map[string]any{})
		add("pack", "Train tickets", map[string]any{"packed": true})
		add("pack", "Travel adapter", map[string]any{"packed": false})
		add("pack", "Rain jacket", map[string]any{})
		for i := range extra {
			add("plan", fmt.Sprintf("Extra %d", i), map[string]any{"date": "2027-05-09"})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return newApp(st), s
}

func enableTravel(t *testing.T, a *App, s state) state {
	t.Helper()
	err := a.st.Update(func(b *kernel.Base, _ time.Time) error {
		sp := b.Spaces[0]
		tr, err := travel.Open(sp, s.E)
		if err != nil {
			return err
		}
		zone, minutes := "Europe/Paris", 45
		if err := tr.Configure(testNow, travel.Setup{Enabled: true, Zone: &zone, Minutes: &minutes}); err != nil {
			return err
		}
		for _, e := range sp.Entities {
			fields := map[string]map[string]any{
				"Morning train":      {"start_time": "08:30", "start_zone": "Europe/London", "end_time": "12:00", "end_zone": "Europe/Paris"},
				"Lunch by the canal": {"start_time": "12:20", "end_time": "13:30"},
				"Gallery visit":      {"start_time": "13:15", "end_time": "15:00"},
				"Hotel":              {"start_time": "14:00", "end_date": "2027-05-10", "end_time": "11:00", "allow_overlap": true},
			}[e.Title]
			if fields == nil {
				continue
			}
			if _, err := sp.PutEntity(b, kernel.EntityInput{ID: e.ID, Values: fields}, testNow); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state{E: s.E, S: s.S, J: &journeyState{Tab: "days"}}
}

func tripView(t *testing.T, a *App, s state, version int, locale string) *wire.View {
	t.Helper()
	req := request(version, s, nil, "")
	req.Locale = locale
	v, err := a.Page(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, fmt.Sprintf("travel %v / %s / %d", s.J, locale, version), v, false)
	if version > 0 {
		checkLowered(t, "trip", v, version)
	}
	return v
}

func tripAction(t *testing.T, v *wire.View, prefix string) *wire.Action {
	t.Helper()
	for _, action := range wire.Actions(v) {
		if strings.HasPrefix(action.ID, prefix) {
			return action
		}
	}
	t.Fatalf("no %q action in %s", prefix, viewText(v))
	return nil
}

func TestTripEntryIsOptInAndAllViewsValidate(t *testing.T) {
	a, s := travelStore(t, 0)
	old := drawPage(t, a, s, 6)
	for _, action := range wire.Actions(old) {
		if strings.HasPrefix(action.ID, "itinerary") {
			t.Fatal("unexpected new entry")
		}
	}
	hidden := s
	hidden.J = &journeyState{}
	if v := drawPage(t, a, hidden, 6); strings.Contains(viewText(v), "Morning train") {
		t.Fatal("disabled itinerary exposed")
	}
	ready := enableTravel(t, a, s)
	entry := tripAction(t, drawPage(t, a, s, 6), "itinerary:open")
	var pushed state
	if entry.Push == nil || json.Unmarshal([]byte(entry.Push.State), &pushed) != nil || pushed.J == nil || pushed.E != s.E {
		t.Fatalf("bad push %+v", entry)
	}
	for _, locale := range []string{"zh-Hans", "ja", "en"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6, 18} {
			for _, tab := range tripTabs {
				ready.J = &journeyState{Tab: tab}
				v := tripView(t, a, ready, version, locale)
				if v.Title != travel.Label(locale, "title") || strings.Contains(viewText(v), "%!") {
					t.Fatalf("bad locale %s: %s", locale, viewText(v))
				}
				if version >= 6 && tab == "packing" {
					if c := v.Sections[1].Items[0].Control; c == nil || c.Kind != "switch" {
						t.Fatal("missing switch")
					}
				}
			}
			ready.J = &journeyState{Moving: true, Draft: "2027-05-15"}
			v := tripView(t, a, ready, version, locale)
			action := tripAction(t, v, "trip_apply:")
			if action.Confirm == "" || !action.Submit {
				t.Fatal("unconfirmed shift")
			}
		}
	}
}

func TestTripPagingPackingAndOldActions(t *testing.T) {
	a, s := travelStore(t, 29)
	ready := enableTravel(t, a, s)
	page := act(t, a, ready, "itinerary:next", nil).View
	if decode(t, page).J.Page != 1 {
		t.Fatal("page lost")
	}
	page = act(t, a, decode(t, page), "itinerary", map[string]string{"trip_tab": "packing"}).View
	if decode(t, page).J.Page != 0 {
		t.Fatal("should start at first packing page")
	}
	action := tripAction(t, page, "trip_pack:")
	if !strings.HasSuffix(action.ID, ":true") {
		t.Fatal(action)
	}
	prev := decode(t, page)
	response := act(t, a, prev, action.ID, nil)
	if response.Toast != "" || !strings.Contains(viewText(response.View), "2/3") {
		t.Fatalf("packing %q %s", response.Toast, viewText(response.View))
	}
	if retry := act(t, a, prev, action.ID, nil); retry.Toast == "" || !strings.Contains(viewText(retry.View), "2/3") {
		t.Fatal("stale tap")
	}
	modern := drawPage(t, a, prev, 6)
	ctrl := modern.Sections[1].Items[0].Control
	if ctrl == nil || !ctrl.On {
		t.Fatal("packing not reflected")
	}
	req := request(6, prev, map[string]string{ctrl.Name: "false"}, ctrl.Action.ID)
	saved, err := a.Act(context.Background(), req)
	if err != nil || saved.Toast != "" || !strings.Contains(viewText(saved.View), "1/3") {
		t.Fatalf("switch save %v %+v", err, saved)
	}
	foreign := ready
	foreign.E = "missing"
	if res := act(t, a, foreign, action.ID, nil); res.Toast == "" {
		t.Fatal("stale trip wrote an item")
	}
}

func TestTripPreviewCommitAndUndo(t *testing.T) {
	a, s := travelStore(t, 0)
	ready := enableTravel(t, a, s)
	edit := act(t, a, ready, "itinerary:move", nil)
	bad := decode(t, edit.View)
	bad.J.Draft = "2027-02-30"
	invalid := tripView(t, a, bad, 18, "en")
	if !strings.Contains(viewText(invalid), travel.Label("en", "bad_dates")) {
		t.Fatal("invalid draft was lost")
	}
	proposed := act(t, a, decode(t, edit.View), "itinerary:preview", map[string]string{"departure": "2027-05-15"})
	next := decode(t, proposed.View)
	action := tripAction(t, proposed.View, "trip_apply:")
	if !strings.Contains(viewText(proposed.View), "2027-05-17") || next.J.Preview == "" {
		t.Fatal("no preview")
	}
	if original := drawPage(t, a, ready, 5); !strings.Contains(viewText(original), "2027-05-08") {
		t.Fatal("preview saved dates")
	}
	if rejected := act(t, a, next, action.ID, map[string]string{"departure": "2027-06-03"}); rejected.Toast == "" {
		t.Fatal("changed draft was accepted")
	}
	changed := act(t, a, next, action.ID, map[string]string{"departure": next.J.Draft})
	if !strings.Contains(viewText(changed.View), "2027-05-15") {
		t.Fatal(changed.Toast)
	}
	stale := drawPage(t, a, next, 6)
	if !strings.Contains(viewText(stale), travel.Label("zh", "stale")) {
		t.Fatal("refresh accepted stale preview")
	}
	if repeated := act(t, a, next, action.ID, nil); repeated.Toast != travel.Label("zh", "stale") {
		t.Fatal("second commit", repeated.Toast)
	}
	undo := tripAction(t, changed.View, "trip_undo:")
	original := act(t, a, decode(t, changed.View), undo.ID, nil)
	if !strings.Contains(viewText(original.View), "2027-05-08") || original.Toast != travel.Label("zh", "undone") {
		t.Fatal(original.Toast)
	}
}

// The optional dump uses only the synthetic fixture above. It is suitable
// for rendering with the real client, with no hub credentials or user data.
func TestTripReviewViews(t *testing.T) {
	dir := os.Getenv("SPACES_TRIP_REVIEW_DIR")
	if dir == "" {
		t.Skip("set SPACES_TRIP_REVIEW_DIR to capture the review fixture")
	}
	a, s := travelStore(t, 0)
	dump := func(name string, v *wire.View) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	dump("before", tripView(t, a, s, 18, "en"))
	ready := enableTravel(t, a, s)
	dump("enabled", tripView(t, a, s, 18, "en"))
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, tab := range tripTabs {
			ready.J = &journeyState{Tab: tab}
			dump(locale+"-"+tab, tripView(t, a, ready, 18, locale))
		}
		ready.J = &journeyState{Moving: true, Draft: "2027-05-15"}
		dump(locale+"-preview", tripView(t, a, ready, 18, locale))
	}
	ready.J = &journeyState{Moving: true, Draft: "2027-05-15"}
	v := tripView(t, a, ready, 18, "en")
	save := tripAction(t, v, "trip_apply:")
	r := &ext.UIRequest{UIParams: wire.UIParams{State: v.State, Action: save.ID, Locale: "en", UIVersion: 18}}
	saved, err := a.Act(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	dump("saved", saved.View)
}
