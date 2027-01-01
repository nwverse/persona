package kb

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// A project's code directories (Project.Dirs) are "<machine>:<path>" entries, the path in its machine's own syntax. An
// entry without a machine holds on every one.

// splitProjectDir is an entry's machine and path, cleaned; an empty path names no directory. C:\code is a Windows path
// without a machine, not a machine C.
func splitProjectDir(entry string) (machine, dir string) {
	machine, dir, ok := strings.Cut(entry, ":")
	if !ok || len(machine) == 1 && strings.HasPrefix(dir, `\`) {
		machine, dir = "", entry
	}
	if dir = strings.TrimSpace(dir); dir != "" {
		dir = proto.NodeClean(dir)
	}
	return strings.TrimSpace(machine), dir
}

// sameProjectDir: a and b name one directory of one machine, however each is written.
func sameProjectDir(a, b string) bool {
	am, ad := splitProjectDir(a)
	bm, bd := splitProjectDir(b)
	return am == bm && (ad == "") == (bd == "") && dirKey(ad) == dirKey(bd)
}

// addProjectDirs is list with the entries of add it does not have yet, cleaned; one that names no directory is left out.
func addProjectDirs(list, add []string) []string {
	for _, entry := range add {
		machine, dir := splitProjectDir(entry)
		if dir == "" || slices.ContainsFunc(list, func(have string) bool { return sameProjectDir(have, entry) }) {
			continue
		}
		if machine != "" {
			dir = machine + ":" + dir
		}
		list = append(list, dir)
	}
	return list
}

// removeProjectDirs is list without the directories remove names, however either is written.
func removeProjectDirs(list, remove []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(have string) bool {
		return slices.ContainsFunc(remove, func(entry string) bool { return sameProjectDir(have, entry) })
	})
}

// dirKey is what directories compare by: proto.NodeKey's form, with forward slashes in one case for a Windows path and
// no trailing slash ("/" itself is "").
func dirKey(dir string) string {
	key := proto.NodeKey(dir)
	if proto.WindowsPath(key) {
		key = strings.ToLower(strings.ReplaceAll(key, `\`, "/"))
	}
	return strings.TrimRight(key, "/")
}

// dirWithin: the directory with key dir is the one with key root, or below it.
func dirWithin(dir, root string) bool {
	return dir == root || strings.HasPrefix(dir, root+"/")
}

// managedRoot is the innermost directory Persona keeps for itself that holds the one with key dir, as a key; "" when
// none does. They are this knowledge base, a state directory (~/.persona: the assistant's and the tracks' directories,
// managers, scratch folders), and the two a node's PERSONA_WORK_DIR can put outside it: task-workspaces, and scratch
// with its to-dos' folders (scratch/todo_…; a repository's own scratch folder is none).
func (e *Engine) managedRoot(dir string) string {
	root := ""
	if own := dirKey(e.Store.Dir); dirWithin(dir, own) {
		root = own
	}
	parts := strings.Split(dir, "/")
	for i, name := range parts {
		if compat.IsStateDir(strings.ToLower(name)) || name == "task-workspaces" ||
			name == "scratch" && i+1 < len(parts) && strings.HasPrefix(parts[i+1], "todo_") {
			if at := strings.Join(parts[:i+1], "/"); len(at) > len(root) {
				root = at
			}
		}
	}
	return root
}

// ProjectsForDir returns the projects whose code directories contain dir on machine (Agents working there). A directory
// registered above one of Persona's own (managedRoot), such as the home directory, does not reach into it: what runs
// there belongs to no project by where it runs. One registered at or below it does.
func (e *Engine) ProjectsForDir(machine, dir string) []*Project {
	if dir == "" {
		return nil
	}
	key := dirKey(dir)
	managed := e.managedRoot(key)
	holds := func(entry string) bool {
		m, path := splitProjectDir(entry)
		if path == "" || m != "" && m != machine {
			return false
		}
		root := dirKey(path)
		return dirWithin(key, root) && (managed == "" || dirWithin(root, managed))
	}
	var out []*Project
	for _, p := range e.Store.Projects() {
		if p.Live() && slices.ContainsFunc(p.Dirs, holds) {
			out = append(out, p)
		}
	}
	return out
}
