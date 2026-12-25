package sessioncache

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	modelHosts = []string{"orca", "herdr"}
	modelNames = []string{"a", "b", "c", "d"}
	modelIDs   = []string{"w1", "w2", "w3"}
)

// modelSpace is a workspace as it really is. The code only sees rows, so it cannot know which is which.
type modelSpace struct {
	host, id, name string
	sessions       []string
	called         map[string]bool // the names lists have shown it under
}

// asListed is what a list said of a workspace.
type asListed struct {
	name     string
	sessions []string
}

// modelComputer is a computer with its workspaces. known is what the lists say is there: each host's as the last list
// with anything of that host showed them.
type modelComputer struct {
	name   string
	spaces []*modelSpace
	known  map[*modelSpace]asListed
	last   map[string]*modelSpace // the workspace each session was listed in last
	ids    map[string]string      // and its id then
}

// A failing case prints what was drawn: computers and workspaces by name, not by address.
func (s *modelSpace) GoString() string    { return fmt.Sprintf("%s %q %v", s.id, s.name, s.sessions) }
func (c *modelComputer) GoString() string { return c.name }

// modelHub is the real code (the book, and the saved pins and mutes through RenamePreferenceSpace) beside a book that
// is never handed over to another process.
type modelHub struct {
	book, stayed *SpaceBook
	pins, mutes  httpauth.PreferencePins
	now          time.Time
	sessions     int
}

func (h *modelHub) carry(r assistantwire.TodoSpaceRenamed) bool {
	read := func(p *httpauth.PreferencePins) func(context.Context) (httpauth.PreferencePins, bool) {
		return func(context.Context) (httpauth.PreferencePins, bool) { return *p, true }
	}
	save := func(p *httpauth.PreferencePins) func(context.Context, httpauth.PreferencePins) error {
		return func(_ context.Context, next httpauth.PreferencePins) error { *p = next; return nil }
	}
	return httpauth.RenamePreferenceSpace(context.Background(), httpauth.PreferenceDeps{Writing: new(sync.Mutex),
		ReadPins: read(&h.pins), SavePins: save(&h.pins), ReadMutes: read(&h.mutes), SaveMutes: save(&h.mutes)},
		r.MachineID+"/"+r.Old, r.MachineID+"/"+r.New) == nil
}

func (h *modelHub) session() string { h.sessions++; return fmt.Sprintf("s%d", h.sessions) }

// open makes a workspace of a host under one of its ids that no other has now; one that is gone may have had it.
func (c *modelComputer) open(t *rapid.T, h *modelHub) {
	host := rapid.SampledFrom(modelHosts).Draw(t, "host")
	id := host + ":" + rapid.SampledFrom(modelIDs).Draw(t, "id")
	if slices.ContainsFunc(c.spaces, func(s *modelSpace) bool { return s.id == id }) {
		t.Skip("the id is taken")
	}
	c.spaces = append(c.spaces, &modelSpace{host: host, id: id, name: rapid.SampledFrom(modelNames).Draw(t, "name"),
		sessions: []string{h.session()}, called: map[string]bool{}})
}

func (c *modelComputer) one(t *rapid.T) *modelSpace {
	if len(c.spaces) == 0 {
		t.Skip("no workspace")
	}
	return rapid.SampledFrom(c.spaces).Draw(t, "workspace")
}

func (c *modelComputer) aSession(t *rapid.T) (*modelSpace, int) {
	s := c.one(t)
	if len(s.sessions) == 0 {
		t.Skip("no session")
	}
	return s, rapid.IntRange(0, len(s.sessions)-1).Draw(t, "session")
}

// list has the computer send its list, of the hosts that answered, takes it as the hub does and checks what came of it.
func (c *modelComputer) list(t *rapid.T, h *modelHub, answered []string) {
	var rows []proto.Session
	is := map[*modelSpace]asListed{}
	for _, s := range rapid.Permutation(c.spaces).Draw(t, "order") {
		for _, id := range s.sessions {
			if slices.Contains(answered, s.host) {
				rows = append(rows, proto.Session{SessionID: id, SpaceKind: s.host, SpaceID: s.id, SpaceName: s.name})
				is[s], c.last[id], c.ids[id] = asListed{s.name, slices.Clone(s.sessions)}, s, s.id
			}
		}
	}
	listed := maps.Clone(is)
	for s, l := range c.known {
		if !slices.ContainsFunc(rows, func(row proto.Session) bool { return row.SpaceKind == s.host }) {
			is[s] = l // nothing of its host, which may not have answered
		}
	}
	if rapid.Bool().Draw(t, "noise") { // rows that say nothing of where anybody is
		rows = append(rows, proto.Session{SessionID: "loose"}, proto.Session{SessionID: "old", SpaceKind: "orca", SpaceID: "orca:w1", SpaceName: "a", Archived: true})
	}
	was, pins, mutes := c.known, h.pins, h.mutes
	said := h.book.Take(c.name, rows, h.now)
	h.book.CarryOver(said, h.carry, 0, 1)
	if len(said) > 0 {
		<-h.book.carried
	}
	if stayed := h.stayed.Take(c.name, rows, h.now); !slices.Equal(said, stayed) {
		t.Fatalf("after a restart the list says %v, without one %v", said, stayed)
	}

	goesBy := func(at map[*modelSpace]asListed, name string, but *modelSpace) (out []*modelSpace) {
		for s, l := range at {
			if l.name == name && s != but {
				out = append(out, s)
			}
		}
		return out
	}
	for _, r := range said {
		if now := goesBy(is, r.New, nil); r.MachineID != c.name || len(now) != 1 || !now[0].called[r.Old] || len(goesBy(is, r.Old, nil)) != 0 {
			t.Fatalf("%v is not what happened: %d workspaces have the new name, %d the old one", r, len(now), len(goesBy(is, r.Old, nil)))
		}
	}
	for what, p := range map[string][2]httpauth.PreferencePins{"pins": {pins, h.pins}, "mutes": {mutes, h.mutes}} {
		before, after := p[0].Spaces, p[1].Spaces
		chosen := func(keys []string, name string) bool { return slices.Contains(keys, c.name+"/"+name) }
		for s, l := range is {
			had := false
			if o, ok := was[s]; ok {
				had = chosen(before, o.name)
				if _, shown := listed[s]; shown && had && !chosen(after, l.name) {
					stays := slices.ContainsFunc(l.sessions, func(id string) bool { return slices.Contains(o.sessions, id) })
					if stays && len(goesBy(is, l.name, s)) == 0 && len(goesBy(is, o.name, s)) == 0 && len(goesBy(was, o.name, s)) == 0 {
						t.Fatalf("%s: the workspace %s has lost its place as it went from %s to %s: %v → %v", what, s.id, o.name, l.name, before, after)
					}
				}
			}
			if chosen(after, l.name) && !had && !chosen(before, l.name) &&
				!slices.ContainsFunc(said, func(r assistantwire.TodoSpaceRenamed) bool {
					return r.New == l.name && s.called[r.Old] && chosen(before, r.Old)
				}) {
				t.Fatalf("%s: the workspace %s (%s) has what nobody chose for it: %v → %v", what, s.id, l.name, before, after)
			}
		}
		others := func(keys []string) []string {
			return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return strings.HasPrefix(k, c.name+"/") })
		}
		sorted := slices.Sorted(slices.Values(after))
		if !slices.Equal(others(before), others(after)) || len(after) > len(before) || len(slices.Compact(sorted)) != len(after) ||
			!slices.Equal(p[0].Sessions, p[1].Sessions) || !slices.Equal(p[0].Allowed, p[1].Allowed) {
			t.Fatalf("%s: another computer's, more than before, one twice or a session's: %+v → %+v", what, p[0], p[1])
		}
	}
	if again := h.book.Take(c.name, rows, h.now); again != nil || h.stayed.Take(c.name, rows, h.now) != nil {
		t.Fatalf("the same list again says %v", again)
	}
	c.known = is
	for s := range listed {
		s.called[s.name] = true
	}
}

// People's pins and mutes stay with the workspaces they were made for, whatever happens to the workspaces, the
// computers and the hub. Random rounds on two computers with the same names, ids and hosts (workspaces opened, closed,
// renamed, two swapping names, an id given out again, sessions started, ended and moved, a computer that sends nothing
// for a while, a host that has not answered, a hub restarted) go through the code the hub runs. After every list:
//
//   - what is said to be renamed was: one workspace has the new name, it is the one that had the old, and nobody has that;
//   - no workspace loses its pin or mute when a session of it is there before and after, unless it shares a name;
//   - none gets one that was not its own or its name's already;
//   - no other computer's changes, none is there twice, and no session's is touched;
//   - the same list again says nothing, and a hub that was restarted says what one that was not does.
func TestRapidSpaceBookKeepsWhatPeopleChose(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := &modelHub{book: new(SpaceBook), stayed: new(SpaceBook), now: bookedAt}
		h.pins.Sessions, h.mutes.Sessions, h.mutes.Allowed = []string{"studio/a"}, []string{"mini/a"}, []string{"studio/s1"}
		var computers []*modelComputer
		for _, name := range []string{"studio", "mini"} {
			c := &modelComputer{name: name, known: map[*modelSpace]asListed{}, last: map[string]*modelSpace{}, ids: map[string]string{}}
			for i := range 3 { // one of each host, and one more
				host := modelHosts[i%len(modelHosts)]
				c.spaces = append(c.spaces, &modelSpace{host: host, id: host + ":" + modelIDs[i], name: rapid.SampledFrom(modelNames).Draw(t, "name"),
					sessions: []string{h.session()}, called: map[string]bool{}})
			}
			computers = append(computers, c)
			c.list(t, h, modelHosts)
		}
		computer := func(t *rapid.T) *modelComputer { return rapid.SampledFrom(computers).Draw(t, "computer") }
		choose := func(p *httpauth.PreferencePins) func(*rapid.T) {
			return func(t *rapid.T) {
				key := computer(t).name + "/" + rapid.SampledFrom(modelNames).Draw(t, "name")
				if i := slices.Index(p.Spaces, key); i >= 0 {
					p.Spaces = slices.Delete(slices.Clone(p.Spaces), i, i+1)
				} else {
					p.Spaces = append(slices.Clone(p.Spaces), key)
				}
			}
		}
		t.Repeat(map[string]func(*rapid.T){
			"open": func(t *rapid.T) { computer(t).open(t, h) },
			"close": func(t *rapid.T) {
				c := computer(t)
				gone := c.one(t)
				c.spaces = slices.DeleteFunc(c.spaces, func(s *modelSpace) bool { return s == gone })
			},
			"rename": func(t *rapid.T) { computer(t).one(t).name = rapid.SampledFrom(modelNames).Draw(t, "name") },
			"swap": func(t *rapid.T) {
				c := computer(t)
				a, b := c.one(t), c.one(t)
				a.name, b.name = b.name, a.name
			},
			"start": func(t *rapid.T) { s := computer(t).one(t); s.sessions = append(s.sessions, h.session()) },
			"end": func(t *rapid.T) {
				s, i := computer(t).aSession(t)
				s.sessions = slices.Delete(s.sessions, i, i+1)
			},
			"move": func(t *rapid.T) {
				c := computer(t)
				from, i := c.aSession(t)
				to, id := c.one(t), from.sessions[i]
				if to == from || to.host != from.host || c.last[id] != nil && c.last[id] != to && c.ids[id] == to.id {
					t.Skip("into another workspace under the very id it was listed in, which no list can tell from a rename")
				}
				from.sessions, to.sessions = slices.Delete(from.sessions, i, i+1), append(to.sessions, id)
			},
			"pin":  choose(&h.pins),
			"mute": choose(&h.mutes),
			"list": func(t *rapid.T) { computer(t).list(t, h, modelHosts) },
			"list again, or some of it": func(t *rapid.T) {
				computer(t).list(t, h, rapid.SliceOfDistinct(rapid.SampledFrom(modelHosts), rapid.ID).Draw(t, "answered"))
			},
			"restart": func(t *rapid.T) {
				raw, err := json.Marshal(h.book)
				if err != nil {
					t.Fatal(err)
				}
				h.book = new(SpaceBook)
				if err := json.Unmarshal(raw, h.book); err != nil {
					t.Fatal(err)
				}
			},
			"time goes by": func(t *rapid.T) {
				h.now = h.now.Add(time.Duration(rapid.IntRange(1, 600).Draw(t, "minutes")) * time.Minute)
			},
		})
	})
}

// What a session runs in is not part of its workspace: a folder's holds an app's chats beside its terminal host's. When
// everything answers, the same lists say the same renames whatever kinds the sessions are of.
func TestRapidSpaceBookKindsDoNotMatter(t *testing.T) {
	kinds := []string{"orca", "codex_app", "dsh"}
	rapid.Check(t, func(t *rapid.T) {
		one, mixed, kind := new(SpaceBook), new(SpaceBook), map[string]string{}
		rows := rapid.SliceOfNDistinct(rapid.Custom(func(t *rapid.T) proto.Session {
			return in(fmt.Sprintf("s%d", rapid.IntRange(1, 6).Draw(t, "session")), rapid.SampledFrom(modelIDs).Draw(t, "id"), rapid.SampledFrom(modelNames).Draw(t, "name"))
		}), 0, 6, func(s proto.Session) string { return s.SessionID })
		for i, list := range rapid.SliceOfN(rows, 1, 6).Draw(t, "lists") {
			asOne, asMixed := slices.Clone(list), slices.Clone(list)
			for j := range asMixed {
				id := asMixed[j].SessionID
				if kind[id] == "" {
					kind[id] = rapid.SampledFrom(kinds).Draw(t, "kind of "+id)
				}
				asMixed[j].SpaceKind = kind[id]
			}
			for _, k := range kinds { // something of each, always: a kind without any may not have answered
				row := in("always "+k, "always "+k, "always "+k)
				asOne = append(asOne, row)
				row.SpaceKind = k
				asMixed = append(asMixed, row)
			}
			now := bookedAt.Add(time.Duration(i) * time.Minute)
			if a, b := one.Take("studio", asOne, now), mixed.Take("studio", asMixed, now); !slices.Equal(a, b) {
				t.Fatalf("list %d: of one kind %v, of several (%v) %v", i, a, kind, b)
			}
		}
	})
}

// Renames are carried over one at a time, in the order they were handed over, each until it went through or its tries
// were used up, however often each fails.
func TestRapidSpaceBookCarriesOverInTurn(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tries := rapid.IntRange(1, 4).Draw(t, "tries")
		var b SpaceBook
		var want, got []string
		var busy atomic.Int32
		fails := map[string]int{}
		carry := func(r assistantwire.TodoSpaceRenamed) bool {
			if busy.Add(1) != 1 {
				got = append(got, "two at once")
			}
			defer busy.Add(-1)
			got = append(got, r.Old)
			fails[r.Old]--
			return fails[r.Old] < 0
		}
		var batches [][]assistantwire.TodoSpaceRenamed
		for i, batch := range rapid.SliceOfN(rapid.SliceOfN(rapid.IntRange(0, 5), 0, 4), 1, 6).Draw(t, "how often each fails") {
			var renamed []assistantwire.TodoSpaceRenamed
			for j, n := range batch {
				name := fmt.Sprintf("%d.%d", i, j)
				fails[name] = n
				renamed = append(renamed, assistantwire.TodoSpaceRenamed{MachineID: "studio", Old: name, New: "x"})
				want = append(want, slices.Repeat([]string{name}, min(n+1, tries))...)
			}
			batches = append(batches, renamed)
		}
		for _, renamed := range batches {
			b.CarryOver(renamed, carry, 0, tries)
		}
		if b.carried != nil {
			<-b.carried
		}
		if !slices.Equal(got, want) {
			t.Fatalf("carried %v, want %v", got, want)
		}
	})
}
