package paths

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Where a client may change files (uploads into a folder, and later renames, moves, deletes; docs/protocol/protocol.md
// "Changing files"): inside the user's home only, once the read guard (pathguard.go) has followed every link, and never in
// the folders that run Persona and the Mac itself. Outside the home everything stays read-only.

// noWriteDirs are folders under the home that are never written to, whole: the hub's and the node's own state,
// the Mac's Library (preferences, keychains, app data), and the system trash folders that nothing here should
// relocate, replace, or edit by hand.
var noWriteDirs = []string{".persona", compat.StateDir, "Library", ".Trash", ".local/share/Trash"}

func errManagerReadOnly(path string) error {
	return &rpc.Error{Code: proto.CodeReadOnly, Message: fmt.Sprintf("%s is in a manager's folder, which is read-only from the phone", path)}
}

func ErrReadOnly(path string) error {
	return &rpc.Error{Code: proto.CodeReadOnly, Message: fmt.Sprintf("%s is read-only from the phone (only folders in the home are writable)", path)}
}

// Writable says whether real (absolute, clean, links already followed) is a place a client may change.
func (n Guard) Writable(real string) error {
	if err := n.OffLimitsResolved(real); err != nil {
		return err
	}
	// A manager's own folder wherever its --dir put it (#5877), whole, as the data folder: its extensions' programs,
	// its knowledge base and its configuration are the manager's to change. With --dir the home itself, the home stays
	// writable (as with PERSONA_HOME=~). Only real folders are looked into: real's last component may be a name to
	// write (an upload's) or a link, which is not followed.
	start := filepath.Dir(real)
	if st, err := os.Lstat(real); err == nil && st.IsDir() {
		start = real
	}
	for d := start; d != filepath.Dir(d); d = filepath.Dir(d) {
		if n.IsManagerDir(d) && !isHome(fold(d), n.home) {
			return errManagerReadOnly(real)
		}
	}
	// Nor is a manager.json written by a client: one naming a hub and a token would make a folder a manager's, its
	// credentials refused and the folder read-only, with nothing the client could undo.
	if strings.HasPrefix(fold(filepath.Base(real)), "manager.json") {
		return ErrReadOnly(real)
	}
	if n.home == "" {
		return ErrReadOnly(real)
	}
	p := fold(real)
	rel, ok := homeRel(p, n.home)
	if !ok {
		if isHome(p, n.home) || n.workRoots.IsConfiguredWorkScratch(p, n.home, n.dir) {
			return nil
		}
		return ErrReadOnly(real)
	}
	if n.workRoots.IsInConfiguredWorkDir(p, n.home, n.dir) {
		if n.workRoots.IsConfiguredWorkScratch(p, n.home, n.dir) {
			return nil
		}
		return ErrReadOnly(real)
	}
	for _, d := range noWriteDirs {
		if d = strings.ToLower(d); rel == d || strings.HasPrefix(rel, d+"/") {
			if machineops.IsPersonaScratchRel(rel) {
				continue
			}
			return ErrReadOnly(real)
		}
	}
	// The data folder wherever PERSONA_HOME puts it (its extensions, knowledge base, managers), as the read guard
	// finds it (#5694). With PERSONA_HOME=~ it is the home itself, which stays writable.
	for _, dir := range n.dataDirs.Get(n.home) {
		if !isHome(dir, n.home) {
			if (p == dir || strings.HasPrefix(p, dir+"/")) && !machineops.IsDataDirScratch(p, dir) {
				return ErrReadOnly(real)
			}
			if drel, ok := homeRel(dir, n.home); ok && (rel == drel || strings.HasPrefix(rel, drel+"/")) && !machineops.IsDataDirScratch(rel, drel) {
				return ErrReadOnly(real)
			}
		}
	}
	return nil
}

// WritableTree says whether real (absolute, clean, links already followed) may be relocated, trashed, or placed as a
// whole entry (file.rename, file.move, file.trash, file.restore, file.copy). Beyond Writable(real), it refuses any
// path equal to or an ancestor of a protected secret/state directory or known agent config directory so relocating an
// ancestor cannot move secrets outside the guard and placing a directory or symlink there cannot plant protected files.
func (n Guard) WritableTree(real string) error {
	if err := n.Writable(real); err != nil {
		return err
	}
	if n.HasProtectedDescendant(real) {
		return ErrReadOnly(real)
	}
	return nil
}

func pathIsOrContains(dir, target string) bool {
	return target == dir || strings.HasPrefix(target, dir+"/")
}

func (n Guard) protectedTargetUnder(p, rel string, hasRel bool, target string) bool {
	tf := fold(target)
	if isHome(tf, n.home) {
		return false
	}
	if pathIsOrContains(p, tf) {
		return true
	}
	if hasRel {
		if trel, ok := homeRel(tf, n.home); ok && pathIsOrContains(rel, trel) {
			return true
		}
	}
	if resolved := localpath.EvalExistingPrefix(target); resolved != "" {
		rf := fold(resolved)
		if !isHome(rf, n.home) && pathIsOrContains(p, rf) {
			return true
		}
	}
	return false
}

func (n Guard) HasProtectedDescendant(real string) bool {
	p := fold(filepath.Clean(real))
	if isHome(p, n.home) {
		return true
	}
	var rel string
	var hasRel bool
	if n.home != "" {
		rel, hasRel = homeRel(p, n.home)
		if hasRel {
			for _, d := range machinefile.SecretHomeDirs {
				if pathIsOrContains(rel, strings.ToLower(d)) {
					return true
				}
			}
			for _, f := range machinefile.SecretHomeFiles {
				if pathIsOrContains(rel, strings.ToLower(f)) {
					return true
				}
			}
			for _, d := range noWriteDirs {
				if pathIsOrContains(rel, strings.ToLower(d)) {
					return true
				}
			}
			if machineops.IsPersonaScratchRoot(rel) {
				return true
			}
		}
	}
	if n.workRoots.HasProtectedWorkDescendant(p, rel, hasRel, n.home, n.dir, homeRel) {
		return true
	}
	for _, dir := range n.dataDirs.Get(n.home) {
		if !isHome(dir, n.home) {
			if pathIsOrContains(p, dir) || machineops.IsDataDirScratchRoot(p, dir) {
				return true
			}
			if hasRel {
				if drel, ok := homeRel(dir, n.home); ok && (pathIsOrContains(rel, drel) || machineops.IsDataDirScratchRoot(rel, drel)) {
					return true
				}
			}
		}
	}
	claude, codex, agyDirs := n.configs.AgentConfigDirs()
	for _, list := range [][]string{claude, codex, agyDirs} {
		for _, c := range list {
			if n.protectedTargetUnder(p, rel, hasRel, c) {
				return true
			}
		}
	}
	return false
}

// isHome: the folded path p is the home itself, as written or with its links followed.
func isHome(p, home string) bool {
	if home == "" {
		return false
	}
	home = filepath.Clean(home)
	if p == fold(home) {
		return true
	}
	real, err := localpath.EvalPathLinks(home)
	return err == nil && p == fold(real)
}

// WritableDir resolves a folder to write into like a listing does (~/, relative to cwd) and checks it is an
// existing directory a client may change. shown is the path as the app knows it, real the one behind its links.
func (n Guard) WritableDir(path, cwd string) (string, string, error) {
	return n.UploadDir(path, cwd, false)
}

// UploadDir admits the trusted manager migration as the only exception to the data directory policy.
func (n Guard) UploadDir(path, cwd string, migration bool) (shown, real string, err error) {
	if strings.TrimSpace(path) == "" {
		return "", "", errors.New("empty path")
	}
	shown, real, err = n.ResolveDir(path, cwd)
	if err != nil {
		return "", "", err
	}
	check := n.Writable
	if migration {
		check = n.AssistantMigrationWritable
	}
	if err := check(real); err != nil {
		return "", "", err
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", "", n.explainDenied(shown, n.home, err)
	}
	if !st.IsDir() {
		return "", "", fmt.Errorf("%s is not a folder", shown)
	}
	return shown, real, nil
}

// AssistantMigrationWritable allows the migration exception only in the trusted manager's own assistant directory.
// The policy checks the exact identity and physical path; off-limits secrets and agent-startup protection still run.
func (n Guard) AssistantMigrationWritable(real string) error {
	absolute := filelocal.AbsLocal(real)
	if err := workspace.CheckAssistantMigrationPath(n.assistantManagerID.Load(), n.dataDirs.Get(n.home), absolute, n.RealPath); err != nil {
		if errors.Is(err, workspace.ErrAssistantMigrationDenied) {
			return ErrReadOnly(absolute)
		}
		return n.explainDenied(absolute, n.home, err)
	}
	if err := n.OffLimitsResolved(absolute); err != nil {
		return err
	}
	return filelocal.AgentStartupWritable(absolute, n.home, n)
}

// ErrExists: a file of that name is already in the folder; the app asks to replace it or keep both.
func ErrExists(name string) error {
	data, _ := json.Marshal(map[string]any{"name": name})
	return &rpc.Error{Code: proto.CodeExists, Message: fmt.Sprintf("%s already exists", name), Data: data}
}
