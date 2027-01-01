package kb

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

// remove_dirs takes an entry off however it is written, after what the same update adds; nothing but the named
// machine's entry goes.
func TestProjectRemoveDirs(t *testing.T) {
	for name, c := range map[string]struct{ have, add, remove, want []string }{
		"the entry as written":   {have: []string{"box:/code/app", "box:/code/web"}, remove: []string{"box:/code/app"}, want: []string{"box:/code/web"}},
		"the last one":           {have: []string{"box:/code/app"}, remove: []string{"box:/code/app"}},
		"another spelling":       {have: []string{"box:/code/app/", "pc:C:/Code/App"}, remove: []string{"box: /code/./app", `pc:c:\code\app\`}},
		"added and removed":      {have: []string{"box:/code/web"}, add: []string{"box:/code/app/", "box:/code/api"}, remove: []string{"box:/code/app"}, want: []string{"box:/code/web", "box:/code/api"}},
		"only that machine's":    {have: []string{"box:/code", "mac:/code", "/code"}, remove: []string{"box:/code"}, want: []string{"mac:/code", "/code"}},
		"not what is below":      {have: []string{"box:/code/app", "box:/"}, remove: []string{"box:/code", "box:", ""}, want: []string{"box:/code/app", "box:/"}},
		"adding cleans and dups": {have: []string{"box:/code/app/"}, add: []string{"box:/code/app", " box:/code/web// ", `C:\code\`, `pc:c:/code/`, "box:", " "}, want: []string{"box:/code/app/", "box:/code/web", `C:\code`, `pc:C:\code`}},
	} {
		t.Run(name, func(t *testing.T) {
			e := editEngine(t)
			if err := e.Store.PutProject(&Project{Slug: "garden", Name: "Garden", Status: "active", Dirs: c.have}); err != nil {
				t.Fatal(err)
			}
			editApply(t, e, KindProject, "garden", Update{Dirs: c.add, RemoveDirs: c.remove})
			if p, _ := e.Store.Project("garden"); !slices.Equal(p.Dirs, c.want) {
				t.Fatalf("dirs %q, want %q", p.Dirs, c.want)
			}
		})
	}
}

// A removal holds dirs as an addition does: against a stale background write, and against an extension.
func TestRemoveDirsHoldsTheField(t *testing.T) {
	e := editEngine(t)
	if err := e.Store.PutProject(&Project{Slug: "garden", Name: "Garden", Status: "active", Dirs: []string{"box:/home/me", "box:/code"}}); err != nil {
		t.Fatal(err)
	}
	stale, _ := e.Store.Project("garden")
	res := extApply(t, e, "curator", KindProject, "garden", Update{RemoveDirs: []string{"box:/code"}})
	p, _ := e.Store.Project("garden")
	var before []string
	if err := json.Unmarshal(res.Before["dirs"], &before); err != nil || !slices.Equal(before, stale.Dirs) || p.Provenance["dirs"].By != "ext:curator" {
		t.Fatalf("before %q (%v), provenance %+v", before, err, p.Provenance)
	}
	editApply(t, e, KindProject, "garden", Update{RemoveDirs: []string{"box:/home/me"}})
	if err := e.Store.PutProject(stale); err != nil {
		t.Fatal(err)
	}
	p, _ = e.Store.Project("garden")
	if len(p.Dirs) != 0 || !slices.Contains(p.LockedFields, "dirs") || p.Provenance["dirs"].By != "" {
		t.Fatalf("the user's removal did not hold: %+v", p)
	}
	_, err := e.ApplyExtension(KindProject, "garden", Update{RemoveDirs: []string{"box:/code"}}, ExtensionWrite{Extension: "curator"})
	if owners := conflictOwners(t, err); owners["dirs"] != UserWriter {
		t.Fatalf("owners %v", owners)
	}
}

// A project's directory holds what is below it, in either system's spelling, but one above a directory Persona keeps
// for itself does not reach into that.
func TestProjectsForDir(t *testing.T) {
	e := editEngine(t)
	for _, c := range []struct {
		entry, dir string
		want       bool
	}{
		{"box:/repo", "/repo", true},
		{"box:/repo/", "/repo", true},
		{"box:/repo", "/repo/subpkg/", true},
		{"box:/repo", "/code/../repo/subpkg", true},
		{"/repo", "/repo/subpkg", true},
		{"box:/", "/repo", true},
		{"mac:/repo", "/repo", false},
		{"box:/repo", "/repository", false},
		{"box:/repo/subpkg", "/repo", false},
		{"box:", "/repo", false},
		{"box:/repo", "", false},
		{`box:C:\code`, `c:/Code/App/`, true},
		{`C:\code\`, `C:\code\app`, true},
		{`box:C:\code`, `C:\codes`, false},
		{"box:/", `C:\code`, false},

		// Names that only look like Persona's stay the repository's own.
		{"box:/repo", "/repo/scratch/plot", true},
		{"box:/repo", "/repo/scratch", true},
		{"box:/repo", "/repo/persona/managers/api", true},

		// Above Persona's own directories.
		{"box:/home/me", "/home/me/code/app", true},
		{"box:/home/me", "/home/me/.persona", false},
		{"box:/home/me", "/home/me/.persona/assistant", false},
		{"box:/home/me", "/home/me/code/../.persona/tracks/garden/work/", false},
		{"box:/home/me", "/home/me/.persona/managers/m-0a1b2c/data", false},
		{"box:/home/me", "/home/me/.persona/scratch/todo_0a1b", false},
		{"box:/home/me", "/home/me/" + compat.StateDir + "/scratch/todo_0a1b", false},
		{"box:/", "/home/me/.persona/health", false},
		{"/home", "/home/me/.persona/space-work/garden/todo_0a1b", false},
		{"box:/mnt/big", "/mnt/big/persona/scratch/todo_0a1b/src", false}, // PERSONA_WORK_DIR
		{"box:/mnt/big", "/mnt/big/persona/task-workspaces/0a1b", false},
		{`box:C:\Users\me`, `C:\Users\me\.persona\scratch\todo_0a1b`, false},
		{`box:C:\Users\me`, `C:\Users\me\code`, true},
		{"box:/", e.Store.Dir + "/chats", false}, // a knowledge base kept elsewhere (kb_dir)

		// At or below them.
		{"box:/home/me/.persona/tracks/garden", "/home/me/.persona/tracks/garden/work", true},
		{"box:/home/me/.persona", "/home/me/.persona/assistant", true},
		{"box:/home/me/.persona", "/home/me/.persona/scratch/todo_0a1b", false}, // a to-do's folder is its own
		{"box:/home/me/.persona/scratch", "/home/me/.persona/scratch/todo_0a1b", true},
		{"box:/home/me/.persona/scratch/todo_0a1b", "/home/me/.persona/scratch/todo_0a1b/src", true},
		{"box:" + e.Store.Dir, e.Store.Dir + "/chats", true},
	} {
		if err := e.Store.PutProject(&Project{Slug: "garden", Name: "Garden", Status: "active", Dirs: []string{c.entry}}); err != nil {
			t.Fatal(err)
		}
		if got := len(e.ProjectsForDir("box", c.dir)) == 1; got != c.want {
			t.Errorf("%q holds %q: %v, want %v", c.entry, c.dir, got, c.want)
		}
	}
}
