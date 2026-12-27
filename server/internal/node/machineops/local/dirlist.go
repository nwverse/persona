package local

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// MaxDirEntries caps one file-tree directory listing after sorting.
const MaxDirEntries = 2000

// dirEntry is one row of the phone's file tree. Exposed via alias so the application package adds
// no exported-field record.
type dirEntry struct {
	Name    string    `json:"name"`
	Dir     bool      `json:"dir"`
	Symlink bool      `json:"symlink,omitempty"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
	// Ignored: Git ignores it (the tree dims it); never set outside a repository or without git.
	Ignored bool `json:"ignored,omitempty"`
	// LinkTarget: what a symlink says (its text, as readlink gives it); LinkBroken: what it points to is not there, or
	// a loop of links. A link is never followed for the listing beyond telling a folder from a file; Size and ModTime
	// are its target's when that can be read, otherwise the link's own (#5827).
	LinkTarget string `json:"link_target,omitempty"`
	LinkBroken bool   `json:"link_broken,omitempty"`
}

// DirEntry is the construction alias for dirEntry.
type DirEntry = dirEntry

// TreeEntry is a folder entry in display order before its size and mtime are populated.
type TreeEntry struct {
	dirEntry DirEntry
	key      string
	entry    os.DirEntry
	target   os.FileInfo
}

// Entry returns the underlying os.DirEntry.
func (t TreeEntry) Entry() os.DirEntry { return t.entry }

// OrderDirEntries sorts the entries of real the way the file tree shows them: directories first,
// then files, each by name (case-insensitive, byte order breaking ties). Symlinks are resolved
// through statSafe so linked directories sort with directories while respecting the path guard.
func OrderDirEntries(real string, ents []os.DirEntry, statSafe func(string) (string, os.FileInfo, error), isLinkLoop func(error) bool) []TreeEntry {
	all := make([]TreeEntry, len(ents))
	for i, e := range ents {
		d := DirEntry{Name: e.Name(), Dir: e.IsDir(), Symlink: e.Type()&os.ModeSymlink != 0}
		var target os.FileInfo
		if d.Symlink && statSafe != nil {
			_, st, err := statSafe(filepath.Join(real, d.Name))
			switch {
			case err == nil:
				d.Dir, target = st.IsDir(), st
			case errors.Is(err, fs.ErrNotExist) || (isLinkLoop != nil && isLinkLoop(err)):
				d.LinkBroken = true
			}
		}
		all[i] = TreeEntry{dirEntry: d, key: strings.ToLower(d.Name), entry: e, target: target}
	}
	slices.SortFunc(all, func(a, b TreeEntry) int {
		if a.dirEntry.Dir != b.dirEntry.Dir {
			if a.dirEntry.Dir {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.key, b.key); c != 0 {
			return c
		}
		return strings.Compare(a.dirEntry.Name, b.dirEntry.Name)
	})
	return all
}

// BuildDirListing sorts ents with OrderDirEntries, caps at MaxDirEntries, populates size/mtime and
// symlink targets only for kept entries, and invokes markIgnored when non-nil.
func BuildDirListing(real string, ents []os.DirEntry, statSafe func(string) (string, os.FileInfo, error), isLinkLoop func(error) bool, markIgnored func(string, []DirEntry)) ([]DirEntry, bool) {
	all := OrderDirEntries(real, ents, statSafe, isLinkLoop)
	list := make([]DirEntry, min(len(all), MaxDirEntries))
	for i := range list {
		list[i] = all[i].dirEntry
		if info, err := all[i].entry.Info(); err == nil {
			list[i].Size, list[i].ModTime = info.Size(), info.ModTime()
		}
		if list[i].Symlink {
			if target, err := os.Readlink(filepath.Join(real, list[i].Name)); err == nil {
				list[i].LinkTarget = target
			}
			if t := all[i].target; t != nil {
				list[i].Size, list[i].ModTime = t.Size(), t.ModTime()
			}
		}
	}
	if markIgnored != nil {
		markIgnored(real, list)
	}
	return list, len(ents) > MaxDirEntries
}
