// Package filescan lists files beneath a directory for the local command palette and other
// callers. In a git repository it lists what git tracks plus untracked, non-ignored files; elsewhere
// it performs a bounded breadth-first walk. It never follows directory symlinks and applies a caller
// supplied off-limits predicate, so the node keeps its path guard and home directory while the
// listing engine is standalone and testable.
//
//persona:layer application
package filescan

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/taskworkspace/local"
)

const (
	// MaxFiles caps one listing; a bigger tree comes back truncated (the walk keeps shallow files).
	MaxFiles = 50000
	// WalkBudget bounds the walk of a directory that is not a repository.
	WalkBudget = 5 * time.Second
	// GitBudget bounds git ls-files.
	GitBudget = 10 * time.Second
)

// SkipDirs are the directories a walk does not enter: version control and build caches.
var SkipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true, "__pycache__": true, ".cache": true,
	".gradle": true, ".tox": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true,
	".next": true, ".nuxt": true, ".turbo": true, ".parcel-cache": true, ".venv": true, "DerivedData": true,
	".Trash": true,
}

// Result is one file listing.
type Result struct {
	Cwd       string   `json:"cwd"`
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated"`
	Source    string   `json:"source"` // "git" or "walk"
}

// OffLimits reports whether a canonical path must not be listed. A nil predicate allows everything.
type OffLimits func(canonical string) error

// Scanner lists files under one canonical directory.
type Scanner struct {
	// Home is the user's home directory; the walk skips ~/Library at its top level.
	Home string
	// Guard rejects canonical paths the node's path guard refuses.
	Guard OffLimits
	// GitCmd builds the git ls-files command; nil uses the shared local git wrapper.
	GitCmd func(ctx context.Context, dir string, args ...string) *exec.Cmd
}

// List returns the git listing when the directory is inside a work tree and git succeeds, otherwise
// the bounded breadth-first walk.
func (s *Scanner) List(ctx context.Context, real string, limit int) *Result {
	if res := s.GitFiles(ctx, real, limit); res != nil {
		return res
	}
	return s.WalkFiles(ctx, real, limit)
}

func (s *Scanner) guarded(p string) bool {
	return s.Guard != nil && s.Guard(p) != nil
}

func (s *Scanner) gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	if s.GitCmd != nil {
		return s.GitCmd(ctx, dir, args...)
	}
	return local.GitCmd(ctx, dir, args...)
}

// GitFiles is git ls-files for a directory inside a work tree, or nil when it is not one (or git is
// unavailable).
func (s *Scanner) GitFiles(ctx context.Context, real string, limit int) *Result {
	ctx, cancel := context.WithTimeout(ctx, GitBudget)
	defer cancel()
	cmd := s.gitCommand(ctx, real, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	if err := cmd.Start(); err != nil {
		return nil
	}
	res := &Result{Source: "git", Files: []string{}}
	seen := map[string]bool{}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		rel := sc.Text()
		if rel == "" || seen[rel] { // a file in a merge conflict is listed once per stage
			continue
		}
		seen[rel] = true
		full := filepath.Join(real, filepath.FromSlash(rel))
		if s.guarded(full) {
			continue
		}
		// Not what git lists but is gone, nor a submodule's folder.
		if st, err := os.Lstat(full); err != nil || st.IsDir() {
			continue
		}
		if len(res.Files) >= limit {
			res.Truncated = true
			break
		}
		res.Files = append(res.Files, rel)
	}
	if res.Truncated || sc.Err() != nil {
		cancel() // stop git; the rest is not wanted
	}
	if err := cmd.Wait(); err != nil && !res.Truncated && sc.Err() == nil {
		return nil // not a repository (exit 128), or git failed
	}
	return res
}

// WalkFiles lists real breadth first, so a tree too big for the caps keeps its shallow files.
func (s *Scanner) WalkFiles(ctx context.Context, real string, limit int) *Result {
	ctx, cancel := context.WithTimeout(ctx, WalkBudget)
	defer cancel()
	res := &Result{Source: "walk", Files: []string{}}
	queue := []string{""}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		if ctx.Err() != nil {
			res.Truncated = true
			break
		}
		ents, err := os.ReadDir(filepath.Join(real, filepath.FromSlash(rel))) // sorted by name
		if err != nil {
			continue
		}
		var dirs []string
		for _, e := range ents {
			name := e.Name()
			child := name
			if rel != "" {
				child = rel + "/" + name
			}
			full := filepath.Join(real, filepath.FromSlash(child))
			if s.guarded(full) {
				continue
			}
			if e.IsDir() { // a link to a directory is not IsDir: listed as a file and not entered
				if !SkipDirs[name] && !(rel == "" && s.Home != "" && real == filepath.Clean(s.Home) && name == "Library") {
					dirs = append(dirs, child)
				}
				continue
			}
			if len(res.Files) >= limit {
				res.Truncated = true
				return res
			}
			res.Files = append(res.Files, child)
		}
		queue = append(queue, dirs...)
	}
	return res
}
