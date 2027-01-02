package kb

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/compat"
)

// rapidDir is a directory as the properties mean it, whatever way it is written. What they expect of an entry comes
// from it alone, never from the code under test.
type rapidDir struct {
	machine string // "" for none
	volume  string // "" on Linux and macOS, else a drive (C:) or a share (\\server\share)
	parts   []string
}

// The volumes and machines every property goes through in each run, so none is left to chance.
var (
	rapidVolumes  = []string{"unix", "drive", "share"}
	rapidMachines = []string{"none", "letter", "name"}
)

func (d rapidDir) windows() bool { return d.volume != "" }
func (d rapidDir) drive() bool   { return strings.HasSuffix(d.volume, ":") }

// id is one string for one directory of one machine: a Windows one is the same in any case.
func (d rapidDir) id() string {
	path := d.volume + "\x00" + strings.Join(d.parts, "\x00")
	if d.windows() {
		path = strings.ToLower(path)
	}
	return d.machine + "\x00" + path
}

func (d rapidDir) on(machine string) rapidDir { d.machine = machine; return d }

// up is d's ancestor with n parts, d itself when it has n.
func (d rapidDir) up(n int) rapidDir { d.parts = slices.Clone(d.parts[:n]); return d }

func (d rapidDir) down(parts ...string) rapidDir {
	d.parts = append(slices.Clone(d.parts), parts...)
	return d
}

// beside is a directory next to d whose name starts with d's.
func (d rapidDir) beside() rapidDir {
	return d.up(len(d.parts) - 1).down(d.parts[len(d.parts)-1] + "x")
}

// drawRapidParts draws names none of which is one of Persona's own (they are longer, or have a _ or a leading dot). A
// name on Linux and macOS can hold a colon or a backslash.
func drawRapidParts(rt *rapid.T, windows bool, least, most int) []string {
	names := []*rapid.Generator[string]{rapid.StringMatching(`[a-zA-Z0-9]{1,6}`), rapid.StringMatching(`[a-zA-Z][ .-][a-zA-Z]`)}
	if !windows {
		names = append(names, rapid.StringMatching(`[a-zA-Z][:\\][a-zA-Z]`))
	}
	return rapid.SliceOfN(rapid.OneOf(names...), least, most).Draw(rt, "parts")
}

func drawRapidVolume(rt *rapid.T, volume string) string {
	switch volume {
	case "drive":
		return rapid.StringMatching(`[A-Z]:`).Draw(rt, "drive")
	case "share":
		return rapid.StringMatching(`\\\\[a-zA-Z][a-zA-Z0-9]{0,4}\\[a-zA-Z][a-zA-Z0-9$]{0,4}`).Draw(rt, "share")
	}
	return ""
}

// drawRapidMachine draws a machine's id as httpauth.AdminMachineID has them, lower case.
func drawRapidMachine(rt *rapid.T, machine string) string {
	switch machine {
	case "letter":
		return rapid.StringMatching(`[a-z]`).Draw(rt, "machine")
	case "name":
		return rapid.StringMatching(`[a-z0-9][a-z0-9._-]{1,7}`).Draw(rt, "machine")
	}
	return ""
}

func anyRapidCase(rt *rapid.T, s string) string {
	return rapid.SampledFrom([]string{s, strings.ToLower(s), strings.ToUpper(s)}).Draw(rt, "case")
}

// write is one of the ways to write d's path, and the clean form of that way: separators doubled, steps that lead
// nowhere, one more at the end, a .. above the root, and for Windows either slash and any case.
func (d rapidDir) write(rt *rapid.T) (path, clean string) {
	steps, sep := []string{"/", "/", "//", "/./", "/gone/../"}, "/"
	if d.windows() {
		steps, sep = append(steps, `\`, `\`, `\\`, `\.\`, `\gone\..\`, `/gone\../`), `\`
	}
	step := rapid.SampledFrom(steps)
	volume, parts := d.volume, slices.Clone(d.parts)
	if d.windows() {
		volume = anyRapidCase(rt, volume)
		for i := range parts {
			parts[i] = anyRapidCase(rt, parts[i])
		}
	}
	path, clean = volume, volume
	if d.drive() {
		clean = strings.ToUpper(volume)
	}
	for i, part := range parts {
		if i == 0 && rapid.Bool().Draw(rt, "above the root") {
			path += step.Draw(rt, "step") + ".."
		}
		path += step.Draw(rt, "step") + part
		clean += sep + part
	}
	if len(parts) == 0 && !strings.HasPrefix(d.volume, `\\`) { // / and C:\ keep their slash
		path += step.Draw(rt, "root")
		clean += sep
	} else if rapid.Bool().Draw(rt, "slash at the end") {
		path += step.Draw(rt, "end")
	}
	return path, clean
}

// write's path as an entry of Project.Dirs, and the entry it is stored as.
func (d rapidDir) entry(rt *rapid.T) (entry, stored string) {
	pad := rapid.SampledFrom([]string{"", "", " ", "\t "})
	path, clean := d.write(rt)
	if d.machine == "" {
		if d.drive() && path[2] == '/' { // c:/code is /code on a machine c
			path = strings.ToUpper(path[:1]) + path[1:]
		}
		return pad.Draw(rt, "before") + path + pad.Draw(rt, "after"), clean
	}
	return pad.Draw(rt, "before") + d.machine + pad.Draw(rt, "before the colon") + ":" + pad.Draw(rt, "after the colon") +
		path + pad.Draw(rt, "after"), d.machine + ":" + clean
}

func requireRapidHits(t *testing.T, hits map[string]int, names ...string) {
	t.Helper()
	for _, name := range names {
		if hits[name] == 0 {
			t.Errorf("no run had %q: %v", name, hits)
		}
	}
}

// An entry reads as the machine and the directory it was written from, whatever way it was written, and so does the
// form it is stored in. Two entries are the same exactly when their directories are.
func TestRapidProjectDirEntry(t *testing.T) {
	hits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		for _, volume := range rapidVolumes {
			for _, machine := range rapidMachines {
				if volume == "share" && machine == "letter" {
					continue // m:\\server\share is a path of the drive M
				}
				d := rapidDir{drawRapidMachine(rt, machine), drawRapidVolume(rt, volume), drawRapidParts(rt, volume != "unix", 0, 4)}
				entry, stored := d.entry(rt)
				clean := strings.TrimPrefix(stored, d.machine+":")
				for _, text := range []string{entry, stored} {
					if m, dir := splitProjectDir(text); m != d.machine || dir != clean {
						rt.Fatalf("%q is %q on %q, want %q on %q", text, dir, m, clean, d.machine)
					}
				}
				hits[volume+" on "+machine]++
				if volume == "drive" && machine == "none" {
					text := strings.TrimSpace(entry)
					hits[fmt.Sprintf("bare drive, lower case %v, then %c", text[0] >= 'a', text[2])]++
				}
				if strings.Contains(strings.Join(d.parts, ""), ":") {
					hits["a colon in a name on "+machine]++
				}

				again, _ := d.entry(rt)
				if !sameProjectDir(entry, again) || !sameProjectDir(again, entry) || !sameProjectDir(entry, stored) {
					rt.Fatalf("%q, %q and %q are one directory", entry, again, stored)
				}

				others := map[string]rapidDir{
					"below":           d.down("sub"),
					"another machine": d.on(d.machine + "xy"),
					"another system":  {d.machine, "", d.parts},
				}
				if !d.windows() {
					others["another system"] = rapidDir{d.machine, "Q:", d.parts}
				}
				if len(d.parts) > 0 {
					others["above"] = d.up(len(d.parts) - 1)
					others["beside"] = d.beside()
					name := d.parts[len(d.parts)-1]
					others["another case"] = d.up(len(d.parts) - 1).down(strings.ToUpper(name))
				}
				if d.machine != "" {
					others["no machine"] = d.on("")
				}
				for _, name := range slices.Sorted(maps.Keys(others)) {
					other := others[name]
					text, _ := other.entry(rt)
					same := other.id() == d.id()
					if sameProjectDir(entry, text) != same || sameProjectDir(text, entry) != same {
						rt.Fatalf("%q and %q (%s): one directory is %v, want %v", entry, text, name, !same, same)
					}
					hits[name]++
					if name == "another case" && other.parts[len(other.parts)-1] != d.parts[len(d.parts)-1] {
						hits[name+" on "+volume]++
					}
				}
			}
		}
	})
	requireRapidHits(t, hits, "unix on none", "unix on letter", "unix on name", "drive on none", "drive on letter",
		"drive on name", "share on none", "share on name", "bare drive, lower case false, then /",
		`bare drive, lower case false, then \`, `bare drive, lower case true, then \`, "a colon in a name on none",
		"a colon in a name on name", "below", "above", "beside", "another machine", "no machine", "another system",
		"another case on unix", "another case on drive", "another case on share")
}

// What dirs adds is there once, cleaned, in the order it came; what remove_dirs names goes however it is written, and
// nothing else does: not what is above, below or beside it, nor the same directory of another machine.
func TestRapidProjectDirsAddAndRemove(t *testing.T) {
	hits := map[string]int{}
	blanks := []string{"", " ", "box:", " box : ", "m:", ":", "\t"}
	rapid.Check(t, func(rt *rapid.T) {
		var pool []rapidDir // near each other, so that a wrong match has something to hit
		for _, volume := range rapidVolumes {
			d := rapidDir{"", drawRapidVolume(rt, volume), drawRapidParts(rt, volume != "unix", 1, 3)}
			for _, near := range []rapidDir{d, d.up(len(d.parts) - 1), d.down("sub"), d.beside()} {
				pool = append(pool, near, near.on("box"), near.on("mac"))
				if volume != "share" {
					pool = append(pool, near.on("m"))
				}
			}
		}
		write := func(dirs []rapidDir, label string) (entries, stored []string) {
			for _, d := range dirs {
				if rapid.IntRange(0, 4).Draw(rt, label+" blank") == 0 {
					entries = append(entries, rapid.SampledFrom(blanks).Draw(rt, "blank"))
					hits["blank "+label]++
				}
				entry, clean := d.entry(rt)
				entries, stored = append(entries, entry), append(stored, clean)
			}
			return entries, stored
		}
		some := rapid.SliceOfN(rapid.SampledFrom(pool), 1, 24)

		added := some.Draw(rt, "added")
		entries, stored := write(added, "added")
		var want []string
		var kept []rapidDir
		for i, d := range added {
			if slices.ContainsFunc(kept, func(k rapidDir) bool { return k.id() == d.id() }) {
				hits["added twice"]++
				continue
			}
			kept, want = append(kept, d), append(want, stored[i])
		}
		cut := rapid.IntRange(0, len(entries)).Draw(rt, "cut") // in two updates
		list := addProjectDirs(addProjectDirs(nil, entries[:cut]), entries[cut:])
		if !slices.Equal(list, want) {
			rt.Fatalf("%q adds %q, want %q", entries, list, want)
		}
		if twice := addProjectDirs(slices.Clone(list), entries); !slices.Equal(twice, want) {
			rt.Fatalf("%q added again makes %q, want %q", entries, twice, want)
		}

		removed := some.Draw(rt, "removed")
		entries, _ = write(removed, "removed")
		left := []string{}
		for i, d := range kept {
			if slices.ContainsFunc(removed, func(r rapidDir) bool { return r.id() == d.id() }) {
				hits["removed"]++
				continue
			}
			left = append(left, want[i])
			hits["left"]++
			if slices.ContainsFunc(removed, func(r rapidDir) bool { return r.on(d.machine).id() == d.id() }) {
				hits["left: removed on another machine"]++
			}
		}
		if got := removeProjectDirs(list, entries); !slices.Equal(got, left) {
			rt.Fatalf("%q without %q is %q, want %q", list, entries, got, left)
		}
		if !slices.Equal(list, want) {
			rt.Fatalf("removing changed the list it was given: %q, want %q", list, want)
		}
	})
	requireRapidHits(t, hits, "blank added", "blank removed", "added twice", "removed", "left", "left: removed on another machine")
}

// A project's directory holds itself and what is below it, on its machine, except that one above a directory Persona
// keeps for itself holds nothing in there.
func TestRapidProjectsForDir(t *testing.T) {
	e := editEngine(t)
	hits := map[string]int{}
	// check asks for the projects of dir, one project for each of the entries.
	check := func(rt *rapid.T, what string, dir rapidDir, entries map[string]rapidDir, want map[string]bool) {
		for _, name := range slices.Sorted(maps.Keys(entries)) { // in one order, for rapid to replay
			text, _ := entries[name].entry(rt)
			if err := e.Store.PutProject(&Project{Slug: name, Name: name, Status: "active", Dirs: []string{text}}); err != nil {
				rt.Fatal(err)
			}
		}
		path, _ := dir.write(rt)
		got := e.ProjectsForDir("box", path)
		for name := range entries {
			if holds := slices.ContainsFunc(got, func(p *Project) bool { return p.Slug == name }); holds != want[name] {
				p, _ := e.Store.Project(name)
				rt.Fatalf("%s: the %s entry %q holds %q: %v, want %v", what, name, p.Dirs, path, holds, want[name])
			}
			hits[what+", "+name]++
		}
	}
	// around are the entries that hold nothing of dir, and the one that does: an ancestor with least parts or more.
	around := func(rt *rapid.T, dir rapidDir, least int) map[string]rapidDir {
		n := rapid.IntRange(least, len(dir.parts)).Draw(rt, "ancestor")
		mine := rapid.SampledFrom([]string{"", "box"}).Draw(rt, "on")
		return map[string]rapidDir{
			"holding":   dir.up(n).on(mine),
			"itself":    dir.on(mine),
			"elsewhere": dir.up(n).on(rapid.SampledFrom([]string{"mac", "b", "boxx"}).Draw(rt, "elsewhere")),
			"beside":    dir.up(max(n, 1)).beside().on(mine),
			"below":     dir.down("sub").on(mine),
		}
	}
	holding := map[string]bool{"holding": true, "itself": true}

	todo := rapid.StringMatching(`todo_[0-9a-f]{4}`)
	kept := strings.Split(strings.TrimPrefix(e.Store.Dir, "/"), "/")
	rapid.Check(t, func(rt *rapid.T) {
		volume := rapid.SampledFrom(rapidVolumes).Draw(rt, "volume")
		at := rapidDir{"", drawRapidVolume(rt, volume), drawRapidParts(rt, volume != "unix", 0, 2)}
		home := rapidDir{"", "", drawRapidParts(rt, false, 1, 3)} // a PERSONA_HOME with none of Persona's names in it
		_, homePath := home.write(rt)
		app := []string{"managers", "m-" + rapid.StringMatching(`[0-9a-f]{6}`).Draw(rt, "manager")}

		for _, c := range []struct {
			what, home string
			root       rapidDir // the directory Persona keeps
			in         []string // what of it is Persona's, when not all
		}{
			{"state", "", at.down(".persona"), nil},
			{"former state", "", at.down(compat.StateDir), nil},
			{"task workspaces", "", at.down("task-workspaces"), nil},
			{"to-dos", "", at.down("scratch"), []string{todo.Draw(rt, "todo")}},
			{"to-dos in the state", "", at.down(".persona", "scratch"), []string{todo.Draw(rt, "todo")}},
			{"configured home", homePath, home, nil},
			{"an app's manager", homePath + "/" + strings.Join(app, "/"), home, nil},
			{"an app's manager's own", homePath + "/" + strings.Join(app, "/"), home, app},
			{"knowledge base", "", rapidDir{"", "", kept}, nil},
		} {
			t.Setenv("PERSONA_HOME", c.home)
			dir := c.root.down(c.in...).down(drawRapidParts(rt, c.root.windows(), 0, 2)...)
			entries := around(rt, dir, len(c.root.parts))
			entries["broad"] = c.root.up(rapid.IntRange(0, len(c.root.parts)-1).Draw(rt, "broad")).on(entries["itself"].machine)
			entries["root"] = c.root.on(entries["itself"].machine)
			check(rt, c.what, dir, entries, map[string]bool{"holding": true, "itself": true, "root": true})
			hits[c.what+" on "+volume]++
		}

		// Nothing of these is Persona's, however like it: an entry anywhere above holds them.
		for _, c := range []struct {
			what, home string
			dir        rapidDir
		}{
			{"a repository", "", at},
			{"a repository's scratch", "", at.down("scratch", "plot")},
			{"a repository's scratch itself", "", at.down("scratch")},
			{"a to-do's name elsewhere", "", at.down(todo.Draw(rt, "todo"))},
			{"a name like the state's", "", at.down(".personal", "persona", "managers")},
			{"beside a configured home", homePath, home.beside()},
			{"beside an app's manager's", homePath + "/" + strings.Join(app, "/"), home.beside().down("managers")},
		} {
			t.Setenv("PERSONA_HOME", c.home)
			dir := c.dir.down(drawRapidParts(rt, c.dir.windows(), 1, 2)...)
			if c.what == "a repository's scratch itself" {
				dir = c.dir
			}
			check(rt, c.what, dir, around(rt, dir, 0), holding)
		}
	})
	for _, what := range []string{"state", "former state", "task workspaces", "to-dos", "to-dos in the state"} {
		requireRapidHits(t, hits, what+" on unix", what+" on drive", what+" on share")
	}
	for _, what := range []string{"state", "former state", "task workspaces", "to-dos", "to-dos in the state",
		"configured home", "an app's manager", "an app's manager's own", "knowledge base"} {
		requireRapidHits(t, hits, what+", broad", what+", root", what+", holding", what+", elsewhere", what+", beside", what+", below")
	}
	for _, what := range []string{"a repository", "a repository's scratch", "a repository's scratch itself",
		"a to-do's name elsewhere", "a name like the state's", "beside a configured home", "beside an app's manager's"} {
		requireRapidHits(t, hits, what+", holding", what+", itself", what+", elsewhere", what+", beside", what+", below")
	}
}
