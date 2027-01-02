package navbadge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extension"
)

// memStore is a manager's settings; fail, when set, is what reading or changing them answers.
type memStore struct {
	mu   sync.Mutex
	raw  map[string]json.RawMessage
	fail error
}

func (s *memStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil || s.raw[key] == nil {
		return false, s.fail
	}
	return true, json.Unmarshal(s.raw[key], out)
}

func (s *memStore) UpdateSetting(_ context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	next, err := edit(s.raw[key])
	if err == nil {
		if s.raw == nil {
			s.raw = map[string]json.RawMessage{}
		}
		s.raw[key] = next
	}
	return next, err
}

func (s *memStore) setFail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = err
}

// manager is one manager with made-up extensions. events are what it told the apps.
type manager struct {
	*Badges
	mu        sync.Mutex
	installed map[string]*extension.Extension
	events    []map[string]any
	logs      []string
}

func newManager(store *memStore) *manager {
	m := &manager{Badges: &Badges{}, installed: map[string]*extension.Extension{}}
	m.Serve(m.snapshot, func() Store { return store }, func(id string, event map[string]any) {
		// as the apps get it: through JSON, with the extension it is about
		raw, _ := json.Marshal(event)
		got := map[string]any{"type": "extension_ui", "extension": id}
		_ = json.Unmarshal(raw, &got)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.events = append(m.events, got)
	}, func(format string, args ...any) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.logs = append(m.logs, fmt.Sprintf(format, args...))
	})
	return m
}

func (m *manager) snapshot(id string) *extension.Extension {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installed[id]
}

func (m *manager) install(id string, pages ...string) *extension.Extension {
	ui := []map[string]string{{"id": "box", "title": "box", "placement": "machine_section"}}
	for _, page := range pages {
		ui = append(ui, map[string]string{"id": page, "title": page, "placement": "nav_page"})
	}
	contributes, _ := json.Marshal(map[string]any{"ui": ui})
	manifest, err := extension.Parse([]byte(fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": %q, "version": "1.0.0",
		"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/%s"}}, "contributes": %s}`,
		id, id, runtime.GOOS+"-"+runtime.GOARCH, id, contributes)))
	if err != nil {
		panic(err)
	}
	p := &extension.Extension{Record: extension.Record{ID: id}, Manifest: manifest, Full: manifest}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.installed[id] = p
	return p
}

func (m *manager) say(id, page, text string) {
	m.Say(id, json.RawMessage(fmt.Sprintf(`{"contribution": %q, "text": %q}`, page, text)))
}

// told are the events since the last call.
func (m *manager) told() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	events := m.events
	m.events = nil
	return events
}

// place is what an app keeps of a page's entry.
type place struct {
	Badge string
	Off   bool
}

// list is what an app that reads the list has.
func (m *manager) list() map[string]place {
	m.mu.Lock()
	installed := maps.Clone(m.installed)
	m.mu.Unlock()
	places := map[string]place{}
	for id, p := range installed {
		for _, page := range pages(p) {
			badge, off, _ := m.Of(p, page)
			now := place{Off: off}
			if badge != nil {
				now.Badge = badge.Text
			}
			places[id+"/"+page] = now
		}
	}
	return places
}

// follow is what an app that had places has after events (docs/extensions/extensions.md "Badges").
func follow(places map[string]place, events []map[string]any) map[string]place {
	places = maps.Clone(places)
	for _, ev := range events {
		id := ev["extension"].(string)
		for key, p := range places {
			if off, said := ev["badge_off"].(bool); said && strings.HasPrefix(key, id+"/") {
				p.Off = off
			}
			if key == id+"/"+ev["id"].(string) {
				badge, _ := ev["badge"].(map[string]any)
				p.Badge, _ = badge["text"].(string)
			}
			places[key] = p
		}
	}
	return places
}

// merged is what is left of events in a hub that fell behind: a page's newest, where its first was.
func merged(events []map[string]any) []map[string]any {
	queue := bus.NewBroadcastQueue(10_000, 1<<30)
	for _, ev := range events {
		raw, _ := json.Marshal(ev)
		queue.Enqueue("extension_ui", bus.BroadcastCoalesceKey("extension_ui", raw), raw, int64(len(raw)))
	}
	queue.Close()
	var left []map[string]any
	for {
		item, ok := queue.Next()
		if !ok {
			return left
		}
		var ev map[string]any
		_ = json.Unmarshal(item.Data(), &ev)
		left = append(left, ev)
	}
}

// The list and the events give every case of the apps' shared fixture the same answer.
func TestSharedFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../../spec/fixtures/navigation/extension-badges.json")
	if err != nil {
		t.Fatal(err)
	}
	type badge struct{ Text string }
	var fixture struct {
		Cases []struct {
			Name  string
			Input struct {
				Places []struct {
					Extension, ID string
					Badge         *badge
					BadgeOff      bool `json:"badge_off"`
				}
				Events []struct {
					Extension, ID string
					Badge         *badge
					BadgeOff      *bool `json:"badge_off"`
				}
			}
			Expected struct {
				Total struct {
					Count int
					Dot   bool
				}
				Entries map[string]string
			}
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Cases) == 0 {
		t.Fatalf("fixture: %d cases, %v", len(fixture.Cases), err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			m := newManager(&memStore{})
			pagesOf := map[string][]string{}
			for _, p := range c.Input.Places {
				pagesOf[p.Extension] = append(pagesOf[p.Extension], p.ID)
			}
			for id, ids := range pagesOf {
				m.install(id, ids...)
			}
			set := func(id, page string, b *badge, off *bool) {
				text := ""
				if b != nil {
					text = b.Text
				}
				m.say(id, page, text)
				if off != nil {
					if err := m.Choose(t.Context(), m.snapshot(id), !*off); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, p := range c.Input.Places {
				set(p.Extension, p.ID, p.Badge, &p.BadgeOff)
			}
			before := m.list()
			m.told()
			for _, ev := range c.Input.Events {
				set(ev.Extension, ev.ID, ev.Badge, ev.BadgeOff)
			}
			listed := m.list()
			if followed := follow(before, m.told()); !reflect.DeepEqual(followed, listed) {
				t.Errorf("an app that followed the events has %+v, one that reads the list %+v", followed, listed)
			}
			entries, count, word := map[string]string{}, 0, false
			for key, p := range listed {
				if p.Off {
					p.Badge = ""
				}
				entries[key] = p.Badge
				if n, err := strconv.Atoi(p.Badge); err == nil {
					count += n
				} else if p.Badge != "" {
					word = true
				}
			}
			if !reflect.DeepEqual(entries, c.Expected.Entries) {
				t.Errorf("entries %v, want %v", entries, c.Expected.Entries)
			}
			if dot := count == 0 && word; count != c.Expected.Total.Count || dot != c.Expected.Total.Dot {
				t.Errorf("total %d dot %t, want %+v", count, dot, c.Expected.Total)
			}
		})
	}
}

// Whatever extensions say and the owner chooses, in any order, over restarts of the manager, and however far behind the
// hub falls: an app that follows the events has what the list has, a choice changes only when the owner changes it, and
// it never changes what a badge says.
func TestFollowersAgreeWithTheList(t *testing.T) {
	pagesOf := map[string][]string{"calendar": {"agenda", "invites"}, "notes": {"home"}, "tracker": {"open"}}
	ids := slices.Sorted(maps.Keys(pagesOf))
	rapid.Check(t, func(t *rapid.T) {
		store := &memStore{}
		start := func() *manager {
			m := newManager(store)
			for id, pages := range pagesOf {
				m.install(id, pages...)
			}
			if err := m.Load(context.Background()); err != nil {
				t.Fatal(err)
			}
			return m
		}
		m := start()
		said, off := map[string]string{}, map[string]bool{}
		app := m.list()
		t.Repeat(map[string]func(*rapid.T){
			"say": func(t *rapid.T) {
				id := rapid.SampledFrom(ids).Draw(t, "extension")
				page := rapid.SampledFrom(pagesOf[id]).Draw(t, "page")
				text := rapid.SampledFrom([]string{"", "1", "12", "New"}).Draw(t, "text")
				m.say(id, page, text)
				said[id+"/"+page] = text
			},
			"choose": func(t *rapid.T) {
				id, on := rapid.SampledFrom(ids).Draw(t, "extension"), rapid.Bool().Draw(t, "on")
				if err := m.Choose(context.Background(), m.snapshot(id), on); err != nil {
					t.Fatal(err)
				}
				off[id] = !on
			},
			"hub catches up": func(*rapid.T) { app = follow(app, merged(m.told())) },
			"restart": func(*rapid.T) {
				m = start()
				clear(said)    // the extensions say their badges again
				app = m.list() // and the apps read the list again
			},
			"": func(t *rapid.T) {
				want := map[string]place{}
				for id, pages := range pagesOf {
					for _, page := range pages {
						want[id+"/"+page] = place{Badge: said[id+"/"+page], Off: off[id]}
					}
				}
				if got := m.list(); !reflect.DeepEqual(got, want) {
					t.Fatalf("the list has %+v, want %+v", got, want)
				}
				waiting := m.told()
				if got := follow(app, merged(waiting)); !reflect.DeepEqual(got, want) {
					t.Fatalf("an app that followed the events has %+v, want %+v", got, want)
				}
				m.mu.Lock()
				m.events = append(waiting, m.events...)
				m.mu.Unlock()
			},
		})
	})
}

// Without a choice every badge counts; a choice is one extension's, in one manager, and outlives that manager's restart.
func TestChoiceIsOneExtensionsOfOneManager(t *testing.T) {
	store := &memStore{}
	m := newManager(store)
	calendar, tracker := m.install("calendar", "agenda", "invites"), m.install("tracker", "open")
	m.say("calendar", "agenda", "12")
	m.say("tracker", "open", "1")
	for _, p := range []*extension.Extension{calendar, tracker} {
		if on := m.Counted(t.Context(), p); on == nil || !*on {
			t.Errorf("%s by default: %v", p.Record.ID, on)
		}
	}
	if on := m.Counted(t.Context(), m.install("no-page")); on != nil {
		t.Errorf("an extension without a navigation page: %v", *on)
	}
	if err := m.Choose(t.Context(), m.snapshot("no-page"), false); !errors.Is(err, ErrNoPage) {
		t.Errorf("a choice for it: %v", err)
	}
	if err := m.Choose(t.Context(), calendar, false); err != nil {
		t.Fatal(err)
	}
	want := map[string]place{"calendar/agenda": {"12", true}, "calendar/invites": {"", true}, "tracker/open": {"1", false}}
	if got := m.list(); !reflect.DeepEqual(got, want) {
		t.Errorf("turned off: %+v, want %+v", got, want)
	}

	restarted, other := newManager(store), newManager(&memStore{})
	if on := restarted.Counted(t.Context(), restarted.install("calendar", "agenda")); on == nil || *on {
		t.Errorf("after a restart: %v", on)
	}
	if on := other.Counted(t.Context(), other.install("calendar", "agenda")); on == nil || !*on {
		t.Errorf("the same extension in another manager: %v", on)
	}

	renamed := m.install("agenda-plus", "agenda")
	renamed.Record.StorageID = "calendar" // its package has a new id and keeps its data
	m.say("agenda-plus", "agenda", "3")
	if got := m.list()["agenda-plus/agenda"]; got != (place{"3", true}) {
		t.Errorf("under its new id: %+v", got)
	}
	if err := m.Choose(t.Context(), renamed, true); err != nil || m.list()["agenda-plus/agenda"] != (place{"3", false}) {
		t.Errorf("turned on under its new id: %v, %+v", err, m.list())
	}
}

// Devices that change different extensions at once keep every change, even through two processes of one manager (one
// handing over to the next).
func TestConcurrentChoicesAreAllKept(t *testing.T) {
	store := &memStore{}
	managers := []*manager{newManager(store), newManager(store)}
	var wg sync.WaitGroup
	for i := range 24 {
		m, id := managers[i%2], fmt.Sprintf("made-up-%d", i)
		p := m.install(id, "page")
		wg.Go(func() {
			if err := m.Choose(t.Context(), p, false); err != nil {
				t.Errorf("%s: %v", id, err)
			}
			m.say(id, "page", "1")
		})
	}
	wg.Wait()
	var saved settings
	if _, err := store.Setting(t.Context(), settingKey, &saved); err != nil || len(saved.Off) != 24 {
		t.Fatalf("stored %d of 24 choices, %v", len(saved.Off), err)
	}
}

// slowStore answers a moment after it changed, as a database does.
type slowStore struct{ *memStore }

func (s slowStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	raw, err := s.memStore.UpdateSetting(ctx, key, edit)
	aMoment()
	return raw, err
}

// aMoment lets other goroutines go on, now and then for longer.
func aMoment() {
	for range rand.IntN(60) {
		runtime.Gosched()
	}
}

// A badge and the choices of one or two devices at the same time, again and again: afterwards an app that only heard the events,
// the list and the store agree, so nothing overtook anything on its way.
func TestConcurrentBadgesAndChoicesAgree(t *testing.T) {
	store := &memStore{}
	m := newManager(store)
	tell := m.Badges.tell
	m.Serve(m.snapshot, func() Store { return slowStore{store} }, func(id string, event map[string]any) {
		aMoment() // what it says is settled, and is heard later
		tell(id, event)
	}, m.Badges.logf)
	ids := []string{"calendar", "notes", "tracker"}
	for _, id := range ids {
		m.install(id, "page")
	}
	if err := m.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	app := m.list()
	for round := range 400 {
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Go(func() {
				aMoment()
				m.say(id, "page", fmt.Sprint(round))
			})
			for device := range 1 + round%2 {
				on := app[id+"/page"].Off == (device == 0) // one turns it over, a second one turns it back
				wg.Go(func() {
					if err := m.Choose(t.Context(), m.snapshot(id), on); err != nil {
						t.Error(err)
					}
				})
			}
		}
		wg.Wait()
		var saved settings
		if _, err := store.Setting(t.Context(), settingKey, &saved); err != nil {
			t.Fatal(err)
		}
		list := m.list()
		if app = follow(app, m.told()); !reflect.DeepEqual(app, list) {
			t.Fatalf("round %d: the events say %+v, the list %+v", round, app, list)
		}
		for _, id := range ids {
			if got := list[id+"/page"]; got != (place{fmt.Sprint(round), saved.Off[id]}) {
				t.Fatalf("round %d, %s: the list says %+v, the store off=%t", round, id, got, saved.Off[id])
			}
		}
	}
}

// A choice that was not stored is an error, is told to nobody and changes nothing.
func TestFailedSaveChangesNothing(t *testing.T) {
	store := &memStore{}
	m := newManager(store)
	p := m.install("calendar", "agenda")
	m.say("calendar", "agenda", "12")
	if err := m.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.told()
	full := errors.New("the disk is full")
	store.setFail(full)
	if err := m.Choose(t.Context(), p, false); !errors.Is(err, full) {
		t.Errorf("a failed save: %v", err)
	}
	if events := m.told(); len(events) != 0 {
		t.Errorf("a failed save was told: %v", events)
	}
	if got := m.list()["calendar/agenda"]; got != (place{"12", false}) {
		t.Errorf("after a failed save: %+v", got)
	}
}

// While the store cannot say what the owner chose, no badge is shown: it may be one they turned off. Every page the apps
// heard or listed meanwhile is told once the store can say, whoever asks it then.
func TestUnknownChoiceShowsNoBadge(t *testing.T) {
	for _, ask := range []string{"the list", "another choice"} {
		store := &memStore{raw: map[string]json.RawMessage{settingKey: json.RawMessage(`{"off": {"calendar": true, "notes": true}}`)}}
		store.setFail(errors.New("not reachable yet"))
		m := newManager(store)
		calendar, tracker := m.install("calendar", "agenda"), m.install("tracker", "open")
		m.install("notes", "page") // says nothing
		if m.Load(t.Context()) == nil {
			t.Error("a failed read is not reported")
		}
		if on := m.Counted(t.Context(), calendar); on != nil {
			t.Errorf("unknown: %v", *on)
		}
		m.say("calendar", "agenda", "12")
		m.say("tracker", "open", "1")
		listed := m.list()
		if !reflect.DeepEqual(listed, map[string]place{"calendar/agenda": {}, "tracker/open": {}, "notes/page": {}}) {
			t.Errorf("listed while unknown: %+v", listed)
		}
		heard := m.told()
		// one app has the list from now, another one knows the choices from before and keeps them
		app, older := follow(listed, heard), follow(map[string]place{"calendar/agenda": {"11", true}, "tracker/open": {"1", false}}, heard)
		if !reflect.DeepEqual(app, listed) || !reflect.DeepEqual(older, map[string]place{"calendar/agenda": {"", true}, "tracker/open": {}}) {
			t.Errorf("told while unknown: %+v, %+v", app, older)
		}

		store.setFail(nil)
		err, off := m.Load(t.Context()), false
		if ask != "the list" {
			err, off = m.Choose(t.Context(), tracker, false), true
		}
		want := map[string]place{"calendar/agenda": {"12", true}, "tracker/open": {"1", off}, "notes/page": {"", true}}
		if got := m.list(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s, once it can be read: %+v, %v, want %+v", ask, got, err, want)
		}
		if app = follow(app, m.told()); !reflect.DeepEqual(app, want) {
			t.Errorf("%s: the apps were told %+v, want %+v", ask, app, want)
		}
	}
}

// Uninstalling forgets the choice, and one that was waiting for that does not bring it back.
func TestForgottenWithTheExtension(t *testing.T) {
	store := &memStore{}
	m := newManager(store)
	p := m.install("calendar", "agenda")
	if err := m.Choose(t.Context(), p, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	delete(m.installed, "calendar")
	m.mu.Unlock()
	m.Forget(t.Context(), "calendar")
	if err := m.Choose(t.Context(), p, false); !errors.Is(err, ErrGone) {
		t.Errorf("a choice for an uninstalled extension: %v", err)
	}
	if on := m.Counted(t.Context(), m.install("calendar", "agenda")); on == nil || !*on {
		t.Errorf("installed again: %v", on)
	}
	if on := newManager(store).Counted(t.Context(), p); on == nil || !*on {
		t.Errorf("and after a restart: %v", on)
	}
}

// A badge for a contribution the owner switched off is dropped without a word; one the extension never had is logged.
func TestSayDropsWhatHasNoEntry(t *testing.T) {
	m := newManager(&memStore{})
	p := m.install("calendar", "agenda")
	p.Manifest = &extension.Manifest{ID: "calendar", Contributes: map[string]json.RawMessage{}}
	m.say("calendar", "agenda", "3")
	if len(m.logs) != 0 || len(m.told()) != 0 {
		t.Fatalf("a contribution that is switched off: %v", m.logs)
	}
	m.say("calendar", "ghost", "1")
	if len(m.logs) != 1 || !strings.Contains(m.logs[0], `ui.badge for "ghost", which it does not have: dropped`) {
		t.Fatalf("an unknown contribution: %v", m.logs)
	}
}
