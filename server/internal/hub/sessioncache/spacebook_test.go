package sessioncache

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var bookedAt = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

// in is session id in workspace space, which is called name.
func in(id, space, name string) proto.Session {
	return proto.Session{SessionID: id, SpaceKind: "orca", SpaceID: space, SpaceName: name}
}

func with(s proto.Session, change func(*proto.Session)) proto.Session { change(&s); return s }

// listed takes lists in turn and gives what each of them said was renamed, as "old→new" ("" for a list that said nothing).
func listed(b *SpaceBook, lists ...[]proto.Session) []string {
	out := make([]string, len(lists))
	for i, list := range lists {
		var said []string
		for _, r := range b.Take("studio", list, bookedAt.Add(time.Duration(i)*time.Minute)) {
			if r.MachineID != "studio" {
				said = append(said, r.MachineID+"!")
			}
			said = append(said, r.Old+"→"+r.New)
		}
		out[i] = strings.Join(said, " ")
	}
	return out
}

func TestSpaceBookKnowsARenamedWorkspace(t *testing.T) {
	home := func(s *proto.Session) { s.SpaceRole = proto.SessionSpaceHome }
	archived := func(s *proto.Session) { s.Archived = true }
	herdr, app := func(s *proto.Session) { s.SpaceKind = "herdr" }, func(s *proto.Session) { s.SpaceKind = "codex_app" }
	type list = []proto.Session
	for _, c := range []struct {
		name  string
		lists []list
		want  []string // what each list says; those left out say nothing
	}{
		{"renamed", []list{{in("s1", "w1", "bot-2")}, {in("s1", "w1", "Research")}}, []string{"", "bot-2→Research"}},
		{"said once", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "b")}, {in("s1", "w1", "b")}, {in("s1", "w1", "b"), in("s2", "w1", "b")}}, []string{"", "a→b"}},
		{"renamed back", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "b")}, {in("s1", "w1", "a")}}, []string{"", "a→b", "b→a"}},
		{"one of its sessions is enough", []list{{in("s1", "w1", "a"), in("s2", "w1", "a")}, {in("s2", "w1", "b"), in("s3", "w1", "b")}}, []string{"", "a→b"}},
		{"sessions of several kinds are in it", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "a"), app)}, {with(in("s2", "w1", "b"), app), in("s1", "w1", "b")}}, []string{"", "a→b"}},
		{"two hosts use one id", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "b"), herdr)}, {with(in("s2", "w1", "b"), herdr), in("s1", "w1", "c")}}, []string{"", "a→c"}},
		{"several at once, in the list's order", []list{{in("s1", "w1", "a"), in("s2", "w2", "b"), in("s3", "w3", "c")}, {in("s3", "w3", "z"), in("s2", "w2", "b"), in("s1", "w1", "x")}}, []string{"", "c→z a→x"}},

		{"first list", []list{{in("s1", "w1", "a")}}, nil},
		{"nothing listed, ever", []list{nil, {}, nil}, nil},
		{"same workspace, other sessions and order", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s3", "w2", "b"), in("s1", "w1", "a")}}, nil},
		{"two workspaces swap names", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w1", "b"), in("s2", "w2", "a")}}, nil},
		{"a session moved to another workspace", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w2", "b"), in("s2", "w2", "b")}}, nil},
		{"a session moved to a new workspace", []list{{in("s1", "w1", "a")}, {in("s1", "w2", "b")}}, nil},
		{"the host gave the id to another workspace", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s2", "w1", "b")}}, nil},
		{"and a session of the first is opened there later", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s2", "w1", "b")}, {in("s2", "w1", "b"), in("s1", "w1", "b")}}, nil},
		{"a session moved to another host with that id", []list{{in("s1", "w1", "a")}, {with(in("s1", "w1", "b"), herdr)}}, nil},
		{"another workspace still has the old name", []list{{in("s1", "w1", "main"), in("s2", "w2", "main")}, {in("s1", "w1", "fix"), in("s2", "w2", "main")}}, nil},
		{"and it stays that way when that one goes", []list{{in("s1", "w1", "main"), in("s2", "w2", "main")}, {in("s1", "w1", "fix"), in("s2", "w2", "main")}, {in("s1", "w1", "fix")}}, nil},
		{"the home space has the old name", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "b"), with(in("s2", "w0", "a"), home)}}, nil},
		{"another workspace has the new name already", []list{{in("s1", "w1", "fix"), in("s2", "w2", "main")}, {in("s1", "w1", "main"), in("s2", "w2", "main")}}, nil},
		{"two get one new name", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w1", "x"), in("s2", "w2", "x")}}, nil},
		{"the next name is another's old one", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w1", "b"), in("s2", "w2", "c")}}, []string{"", "a→b"}},

		{"the home space", []list{{with(in("s1", "w0", "~"), home)}, {with(in("s1", "w0", "Persona ~/"), home)}}, nil},
		{"becomes the home space", []list{{in("s1", "w0", "a")}, {with(in("s1", "w0", "b"), home)}}, nil},
		{"no longer the home space", []list{{with(in("s1", "w0", "a"), home)}, {in("s1", "w0", "b")}}, nil},
		{"archived rows are from before", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "a"), archived)}, {in("s1", "w1", "b"), with(in("s2", "w1", "a"), archived)}}, []string{"", "a→b"}},
		{"only an archived row is left", []list{{in("s1", "w1", "a")}, {with(in("s1", "w1", "b"), archived)}}, nil},

		{"an empty list between", []list{{in("s1", "w1", "a")}, {}, {in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"a list without that host between", []list{{in("s1", "w1", "a"), in("s2", "w2", "k")}, {in("s2", "w2", "k")}, {in("s2", "w2", "k"), in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"a list with only what another app has in it between", []list{{in("s1", "w1", "a")}, {with(in("s2", "w1", "b"), app)}, {in("s1", "w1", "b"), with(in("s2", "w1", "b"), app)}}, []string{"", "", "a→b"}},
		{"a list without its names between", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "")}, {in("s1", "", "")}, {in("s1", "w1", "b")}}, []string{"", "", "", "a→b"}},
		{"half of it is behind", []list{{in("s1", "w1", "a"), in("s2", "w1", "a")}, {in("s1", "w1", "b"), in("s2", "w1", "a")}, {in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"half of it is behind, for good", []list{{in("s1", "w1", "a"), in("s2", "w1", "a")}, {in("s1", "w1", "b"), in("s2", "w1", "a")}, {in("s2", "w1", "a"), in("s1", "w1", "b")}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := make([]string, len(c.lists))
			copy(want, c.want)
			if got := listed(new(SpaceBook), c.lists...); !slices.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

// Each computer's workspaces are its own, however alike their ids and names are.
func TestSpaceBookKeepsComputersApart(t *testing.T) {
	var b SpaceBook
	a, c := []proto.Session{in("s1", "w1", "a")}, []proto.Session{in("s1", "w1", "b")}
	b.Take("studio", a, bookedAt)
	if got := b.Take("mini", c, bookedAt); got != nil {
		t.Fatalf("another computer's: %v", got)
	}
	want := []assistantwire.TodoSpaceRenamed{{MachineID: "studio", Old: "a", New: "b"}}
	if got := b.Take("studio", c, bookedAt); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The next hub process goes on where this one stopped: the workspaces of a computer that is away, and those the last list did not show,
// are in the record too.
func TestSpaceBookGoesToTheNextProcess(t *testing.T) {
	var b SpaceBook
	was := []proto.Session{in("s1", "w1", "a"), in("s2", "w2", "k"), with(in("s3", "w1", "h"), func(s *proto.Session) { s.SpaceKind = "herdr" })}
	b.Take("studio", was, bookedAt)
	b.Take("studio", was[1:2], bookedAt)
	b.Take("mini", []proto.Session{in("s1", "w1", "m")}, bookedAt)
	raw, err := json.Marshal(&b)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := json.Marshal(&b); string(again) != string(raw) {
		t.Fatalf("not the same each time:\n%s\n%s", raw, again)
	}
	var next SpaceBook
	if err := json.Unmarshal(raw, &next); err != nil {
		t.Fatal(err)
	}
	now := []proto.Session{in("s1", "w1", "b"), in("s2", "w2", "k"), with(in("s3", "w1", "i"), func(s *proto.Session) { s.SpaceKind = "herdr" })}
	want := []assistantwire.TodoSpaceRenamed{{MachineID: "studio", Old: "a", New: "b"}, {MachineID: "studio", Old: "h", New: "i"}}
	if got := next.Take("studio", now, bookedAt.Add(24*time.Hour)); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v (record %s)", got, want, raw)
	}
	if got := next.Take("mini", []proto.Session{in("s1", "w1", "n")}, bookedAt); len(got) != 1 || got[0].Old != "m" {
		t.Fatalf("the other computer's: %v", got)
	}
	// A record without it (an older hub's) or one that does not read leaves the book as it is.
	if json.Unmarshal([]byte(`{"studio":7}`), &next) == nil {
		t.Fatal("a record of another shape reads")
	}
	if got := next.Take("studio", []proto.Session{in("s1", "w1", "c")}, bookedAt); len(got) != 1 {
		t.Fatalf("after a record that does not read: %v", got)
	}
}

// A workspace no list shows any more is forgotten in the end, and only then.
func TestSpaceBookForgetsWhatIsGone(t *testing.T) {
	for _, c := range []struct {
		after time.Duration
		want  int
	}{{placeMemory - time.Hour, 1}, {placeMemory + time.Hour, 0}} {
		var b SpaceBook
		was, without, now := []proto.Session{in("s1", "w1", "a"), in("s2", "w2", "k")}, []proto.Session{in("s2", "w2", "k")}, []proto.Session{in("s1", "w1", "b")}
		b.Take("studio", was, bookedAt)
		b.Take("studio", without, bookedAt)
		b.Take("studio", append(slices.Clone(without), in("s3", "w3", "z")), bookedAt.Add(c.after))
		if got := b.Take("studio", now, bookedAt.Add(c.after)); len(got) != c.want {
			t.Errorf("%v later: %v", c.after, got)
		}
	}
}

// Whatever the lists are: a name is given up only for the one a session's workspace has now, that session having been in it under the old one,
// and only when no workspace has the old name and no other the new one. The same list again says nothing.
func TestSpaceBookLists(t *testing.T) {
	row := rapid.Custom(func(t *rapid.T) proto.Session {
		s := in(rapid.SampledFrom([]string{"s1", "s2", "s3", "s4"}).Draw(t, "session"), rapid.SampledFrom([]string{"w1", "w2", "w3"}).Draw(t, "space"),
			rapid.SampledFrom([]string{"a", "b", "c", ""}).Draw(t, "name"))
		s.SpaceKind = rapid.SampledFrom([]string{"orca", "herdr"}).Draw(t, "kind")
		s.Archived = rapid.IntRange(0, 9).Draw(t, "archived") == 0
		return s
	})
	rapid.Check(t, func(t *rapid.T) {
		var b SpaceBook
		seen := map[string]bool{} // a session, its kind, its workspace and that one's name, in any list so far
		for i, list := range rapid.SliceOfN(rapid.SliceOfN(row, 0, 5), 1, 6).Draw(t, "lists") {
			for _, r := range b.Take("studio", list, bookedAt.Add(time.Duration(i)*time.Second)) {
				proof := false
				spaces := map[string]bool{}
				for _, s := range list {
					if s.Archived {
						continue
					}
					if s.SpaceName == r.Old {
						t.Fatalf("%v: a workspace still has the old name: %v", r, list)
					}
					if s.SpaceName == r.New {
						spaces[s.SpaceID] = true
						proof = proof || seen[fmt.Sprint(s.SessionID, s.SpaceKind, s.SpaceID, r.Old)]
					}
				}
				if !proof || len(spaces) != 1 {
					t.Fatalf("%v from %v: known before: %v, workspaces with the new name: %v", r, list, proof, spaces)
				}
			}
			for _, s := range list {
				seen[fmt.Sprint(s.SessionID, s.SpaceKind, s.SpaceID, s.SpaceName)] = seen[fmt.Sprint(s.SessionID, s.SpaceKind, s.SpaceID, s.SpaceName)] || !s.Archived
			}
			if again := b.Take("studio", list, bookedAt); again != nil {
				t.Fatalf("the same list again: %v", again)
			}
		}
	})
}

// spaceRows is a computer's list of n sessions, five to a workspace.
func spaceRows(n int) []proto.Session {
	list := make([]proto.Session, n)
	for i := range list {
		list[i] = in(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), fmt.Sprintf("repo::/home/example/work/tree-%03d", i/5), fmt.Sprintf("feature/task-%03d", i/5))
	}
	return list
}

// What the book adds to each list a computer sends (500 sessions in 100 workspaces): when the sessions are where they
// were, in another order, and when one went and another came.
func BenchmarkSpaceBookTake(b *testing.B) {
	list := spaceRows(501)
	first, last := list[:500], list[1:]
	moved := append([]proto.Session{list[250]}, slices.Delete(slices.Clone(first), 250, 251)...)
	for _, c := range []struct {
		name  string
		lists [2][]proto.Session
	}{{"same_places", [2][]proto.Session{first, moved}}, {"one_came_one_went", [2][]proto.Session{first, last}}} {
		b.Run(c.name, func(b *testing.B) {
			var book SpaceBook
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if book.Take("studio", c.lists[i%2], bookedAt) != nil {
					b.Fatal("renamed")
				}
			}
		})
	}
}

// The renames are carried over one after the other, off the caller's goroutine, and one that fails holds the next ones back until it is
// done or given up.
func TestSpaceBookCarriesOverInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b SpaceBook
		var done []string
		fail := map[string]int{"b": 2, "c": 99} // how often each fails first
		carry := func(r assistantwire.TodoSpaceRenamed) bool {
			done = append(done, r.Old)
			fail[r.Old]--
			return fail[r.Old] < 0
		}
		rename := func(olds ...string) (out []assistantwire.TodoSpaceRenamed) {
			for _, old := range olds {
				out = append(out, assistantwire.TodoSpaceRenamed{MachineID: "studio", Old: old, New: old + "2"})
			}
			return out
		}
		start := time.Now()
		b.CarryOver(rename("a", "b"), carry, time.Second, 4)
		b.CarryOver(nil, carry, time.Second, 4)
		b.CarryOver(rename("c"), carry, time.Second, 4)
		b.CarryOver(rename("d"), carry, time.Second, 4)
		if len(done) != 0 {
			t.Fatalf("%v on the caller's goroutine", done)
		}
		<-b.carried
		if got, want := strings.Join(done, ""), "a"+"bbb"+"cccc"+"d"; got != want || time.Since(start) != 5*time.Second {
			t.Fatalf("carried %s in %v, want %s in 5s", got, time.Since(start), want)
		}
	})
}

// The name the rename route starts from: a session in the workspace says it, or else a runtime session of it.
func TestSpaceNameOf(t *testing.T) {
	runtime := func(id, workspace, name string) proto.Session {
		return proto.Session{SessionID: id, SourceKind: "runtime", SpaceID: "p", WorkspaceID: workspace, SpaceName: name}
	}
	list := []proto.Session{in("s0", "w1", ""), runtime("r0", "wks", ""), runtime("r1", "wks", "project"), runtime("r2", "wks", "later"), in("s1", "w1", "a"), in("s2", "w1", "b"),
		{SessionID: "s3", WorkspaceID: "pane", SpaceName: "c"}, in("s4", "wks2", "d"), runtime("r3", "wks2", "e")}
	for id, want := range map[string]string{"w1": "a", "p": "project", "wks": "project", "pane": "", "wks2": "d", "none": ""} {
		if got := SpaceNameOf(list, id); got != want {
			t.Errorf("%s is called %q, want %q", id, got, want)
		}
	}
}
