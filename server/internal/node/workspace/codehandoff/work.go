package codehandoff

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// Open checks the received package and makes the copy from it. The copy has no Git folder, no history and no remote.
func (k *Keeper) Open(ctx context.Context, req wire.CodeHandoffOpenRequest) (*wire.CodeHandoffOpened, error) {
	id := req.Grant.ID
	release, err := k.lock(sideWork, id)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(sideWork, id)
	if err != nil {
		return nil, err
	}
	switch {
	case !sameGrant(r.Grant, req.Grant):
		return nil, refuse(wire.CodeHandoffMismatch, "the package is for another task, computer or grant")
	case r.Phase == wire.CodeHandoffActive && r.InSHA256 == req.SHA256 && r.ManifestDigest == req.ManifestDigest:
		m, err := k.loadManifest(r)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(k.dir(sideWork, id), treeName)
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		return &wire.CodeHandoffOpened{Path: path, Files: len(m.Files)}, nil
	case r.Phase != wire.CodeHandoffReceiving:
		return nil, closedRefusal(r)
	case !k.now().Before(r.Grant.ExpiresAt):
		return nil, refuse(wire.CodeHandoffExpired, "the handoff has expired")
	}
	dir, err := k.mustDir(r)
	if err != nil {
		return nil, err
	}
	incoming := filepath.Join(dir, incomingName)
	if err := checkIncoming(incoming, r, req.SHA256); err != nil {
		return nil, err
	}
	var m wire.CodeHandoffManifest
	if err := readList(ctx, incoming, r.Grant.MaxBytes, &m); err != nil {
		return nil, err
	}
	if !sameGrant(m.Grant, r.Grant) || m.Digest() != req.ManifestDigest {
		return nil, refuse(wire.CodeHandoffMismatch, "the package was made for another handoff")
	}
	if err := checkManifest(&m); err != nil {
		return nil, err
	}
	tree := filepath.Join(dir, treeName)
	if err := removeTree(tree); err != nil { // an earlier try that was cut short
		return nil, err
	}
	if err := unpack(ctx, incoming, tree, &m); err != nil {
		if errors.Is(err, fs.ErrExist) {
			err = refuse(wire.CodeHandoffUnsupported, "two of the files have names that are one on this computer")
		}
		return nil, errors.Join(err, removeTree(tree))
	}
	if err := writeJSON(k.manifestPath(sideWork, id), &m); err != nil {
		return nil, err
	}
	r.Phase, r.Tree, r.ManifestDigest = wire.CodeHandoffActive, treeName, req.ManifestDigest
	if err := k.save(r); err != nil {
		return nil, err
	}
	os.Remove(incoming)
	if real, err := filepath.EvalSymlinks(tree); err == nil {
		tree = real // the name its sessions get, too
	}
	return &wire.CodeHandoffOpened{Path: tree, Files: len(m.Files)}, nil
}

// unpack makes files in a new folder. Every name goes through an os.Root, and links come last, so no write follows one.
func unpack(ctx context.Context, archive, tree string, m *wire.CodeHandoffManifest) error {
	files := m.Files
	if err := os.Mkdir(tree, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer root.Close()
	n := 0
	if _, err := walkArchive(ctx, archive, m.Grant.MaxBytes, func(i int, size int64, rd io.Reader) error {
		if i >= len(files) {
			return badPackage(errors.New("more files than its list names"))
		}
		n++
		want := files[i]
		if want.Mode == modeLink {
			if err := copyBlob(io.Discard, rd, size, want); err != nil {
				return err
			}
			if hashBytes([]byte(want.Target)) != want.SHA256 {
				return refuse(wire.CodeHandoffMismatch, "%q does not match its hash", want.Path)
			}
			return nil
		}
		if err := root.MkdirAll(path.Dir(want.Path), 0o700); err != nil {
			return err
		}
		perm := fs.FileMode(0o600)
		if want.Mode == modeExec {
			perm = 0o700
		}
		f, err := root.OpenFile(want.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err // two names that are one file on this system end here
		}
		defer f.Close()
		if err := copyBlob(f, rd, size, want); err != nil {
			return err
		}
		return f.Close()
	}); err != nil {
		return err
	}
	if n != len(files) {
		return badPackage(errors.New("fewer files than its list names"))
	}
	for _, f := range files {
		if f.Mode != modeLink {
			continue
		}
		if err := root.MkdirAll(path.Dir(f.Path), 0o700); err != nil {
			return err
		}
		if err := root.Symlink(f.Target, f.Path); err != nil {
			return err
		}
	}
	return nil
}

// scan reads a copy as it is now: every file with its hash, in order. git holds the paths of Git's own folders and
// odd what is neither a file, a link nor a folder; both are listed, not read.
type scan struct {
	files    []wire.CodeHandoffFile
	git, odd []string
}

// digest identifies the scanned state.
func (s *scan) digest() string {
	h := sha256.New()
	for _, f := range s.files {
		fmt.Fprintf(h, "%q %s %s %q\n", f.Path, f.Mode, f.SHA256, f.Target)
	}
	fmt.Fprintf(h, "%q %q", s.git, s.odd)
	return hex.EncodeToString(h.Sum(nil))
}

func scanTree(ctx context.Context, tree string) (*scan, error) {
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s := &scan{}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if gitDirName(path.Base(p)) {
			s.git = append(s.git, p)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		f, ok, err := scanFile(root, p)
		if err != nil {
			return err
		}
		if !ok {
			s.odd = append(s.odd, p)
			return nil
		}
		s.files = append(s.files, f)
		return nil
	})
	slices.SortFunc(s.files, func(a, b wire.CodeHandoffFile) int { return strings.Compare(a.Path, b.Path) })
	return s, err
}

func scanFile(root *os.Root, p string) (f wire.CodeHandoffFile, ok bool, err error) {
	st, err := root.Lstat(p)
	if err != nil {
		return f, false, err
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(p)
		if err != nil {
			return f, false, err
		}
		target = filepath.ToSlash(target)
		return wire.CodeHandoffFile{Path: p, Mode: modeLink, Size: int64(len(target)), SHA256: hashBytes([]byte(target)), Target: target}, true, nil
	case !st.Mode().IsRegular():
		return f, false, nil
	}
	file, err := openSame(root, p, st)
	if err != nil {
		return f, false, err
	}
	defer file.Close()
	h := sha256.New()
	n, err := io.Copy(h, file)
	return wire.CodeHandoffFile{Path: p, Mode: fileMode(st), Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, true, err
}

// openSame opens the very file st describes: one that a link replaced meanwhile is refused.
func openSame(root *os.Root, p string, st fs.FileInfo) (*os.File, error) {
	file, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	if now, err := file.Stat(); err != nil || !os.SameFile(now, st) {
		file.Close()
		return nil, fmt.Errorf("%q changed while it was read; try again", p)
	}
	return file, nil
}

func fileMode(st fs.FileInfo) string {
	if st.Mode().Perm()&0o100 != 0 {
		return modeExec
	}
	return modeFile
}

// changesOf is what differs between m and the copy. A file system without an executable bit keeps the sent mode.
func changesOf(m *wire.CodeHandoffManifest, s *scan) []wire.CodeHandoffChange {
	now := make(map[string]wire.CodeHandoffFile, len(s.files))
	for _, f := range s.files {
		now[f.Path] = f
	}
	var out []wire.CodeHandoffChange
	for _, was := range m.Files {
		f, ok := now[was.Path]
		delete(now, was.Path)
		if ok && !keepsModes && f.Mode != modeLink {
			f.Mode = was.Mode
		}
		if !ok {
			out = append(out, wire.CodeHandoffChange{Op: wire.CodeHandoffDelete, File: wire.CodeHandoffFile{Path: was.Path}})
		} else if f != was {
			out = append(out, wire.CodeHandoffChange{Op: wire.CodeHandoffModify, File: f})
		}
	}
	for _, f := range now {
		out = append(out, wire.CodeHandoffChange{Op: wire.CodeHandoffAdd, File: f})
	}
	slices.SortFunc(out, func(a, b wire.CodeHandoffChange) int { return strings.Compare(a.File.Path, b.File.Path) })
	return out
}

// Collect closes the copy to its sessions and packs what changed. The copy moves to a new name first, so later writes
// to the old path miss it, and it stays closed until the source has stored the changes (Purge) or refused them (Reopen).
func (k *Keeper) Collect(ctx context.Context, req wire.CodeHandoffCollectRequest) (*wire.CodeHandoffPackage, error) {
	release, err := k.lock(sideWork, req.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(sideWork, req.ID)
	if err != nil {
		return nil, err
	}
	switch {
	case r.Phase == wire.CodeHandoffFrozen && r.Out != nil:
		return r.Out, nil // the same call again
	case r.Phase == wire.CodeHandoffActive && !k.now().Before(r.Grant.ExpiresAt) && !req.Rescue:
		return nil, refuse(wire.CodeHandoffExpired, "the handoff has expired; its files are closed")
	case r.Phase == wire.CodeHandoffActive, r.Phase == wire.CodeHandoffFrozen, r.Phase == wire.CodeHandoffSealed && r.Tree != "" && req.Rescue:
	default:
		return nil, closedRefusal(r)
	}
	dir, err := k.mustDir(r)
	if err != nil {
		return nil, err
	}
	m, err := k.loadManifest(r)
	if err != nil {
		return nil, err
	}
	if r.Phase != wire.CodeHandoffFrozen { // else a stop cut the last collection short
		r.FrozenFrom = r.Phase
	}
	if err := k.move(r, dir, "frozen", wire.CodeHandoffFrozen); err != nil {
		return nil, err
	}
	// The Agent that returns it still runs, and its folder is this one under any name: now nothing in it can be written.
	if err := writable(filepath.Join(dir, r.Tree), false); err != nil {
		return nil, errors.Join(refuse(wire.CodeHandoffUnsupported, "the copy could not be closed for the return: %q", err.Error()), k.thaw(r, dir))
	}
	pkg, err := k.collect(ctx, r, dir, m, req.DropIgnored)
	if err == nil {
		r.Out = pkg
		err = k.save(r)
	}
	if err != nil {
		if refusalCode(err) == "" && ctx.Err() == nil { // the copy is open again, so the caller has to know it is not under way
			err = refuse(wire.CodeHandoffUnsupported, "the copy cannot be read: %q. Mend it and return again", err.Error())
		}
		return nil, errors.Join(err, k.thaw(r, dir))
	}
	return pkg, nil
}

// move gives the copy a new, unguessable name.
func (k *Keeper) move(r *record, dir, name string, phase wire.CodeHandoffPhase) error {
	return k.moveTo(r, dir, name+"-"+strings.ToLower(rand.Text()), phase)
}

// moveTo renames the copy and records the name. A stop between the two is healed by locate, which looks for the copy
// under any of the names it can have.
func (k *Keeper) moveTo(r *record, dir, to string, phase wire.CodeHandoffPhase) error {
	if err := locate(r, dir); err != nil {
		return err
	}
	from := filepath.Join(dir, r.Tree)
	if err := openFolders(from); err != nil { // a sealed copy's folders are shut
		return err
	}
	if err := os.Rename(from, filepath.Join(dir, to)); err != nil {
		return err
	}
	syncDir(dir)
	r.Tree, r.Phase = to, phase
	return k.save(r)
}

// locate corrects r.Tree when the copy was renamed and the record was not written any more.
func locate(r *record, dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, r.Tree)); err == nil && r.Tree != "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name, _, _ := strings.Cut(e.Name(), "-")
		if e.IsDir() && slices.Contains([]string{treeName, "frozen", "sealed", "closing"}, name) {
			r.Tree = e.Name()
			return nil
		}
	}
	return refuse(wire.CodeHandoffUnknown, "the copy of handoff %s is gone", r.Grant.ID)
}

// thaw gives a copy that could not be collected back to where it was.
func (k *Keeper) thaw(r *record, dir string) error {
	from := r.FrozenFrom
	r.FrozenFrom, r.Out = "", nil
	os.Remove(filepath.Join(dir, outgoingName))
	if from == wire.CodeHandoffSealed || !k.now().Before(r.Grant.ExpiresAt) {
		if err := k.move(r, dir, "sealed", wire.CodeHandoffSealed); err != nil {
			return err
		}
		if r.Reason == "" {
			r.Reason = wire.CodeHandoffExpired
		}
		return errors.Join(k.save(r), shutFolders(filepath.Join(dir, r.Tree)))
	}
	if err := k.moveTo(r, dir, treeName, wire.CodeHandoffActive); err != nil {
		return err
	}
	return writable(filepath.Join(dir, treeName), true)
}

func (k *Keeper) collect(ctx context.Context, r *record, dir string, m *wire.CodeHandoffManifest, dropIgnored bool) (pkg *wire.CodeHandoffPackage, err error) {
	tree := filepath.Join(dir, r.Tree)
	s, err := scanTree(ctx, tree)
	if err != nil {
		return nil, err
	}
	if len(s.git) > 0 {
		return nil, refuse(wire.CodeHandoffPath, "the copy holds Git folders, which are not taken back: %s. Remove them and return again", some(s.git))
	}
	if len(s.odd) > 0 {
		return nil, refuse(wire.CodeHandoffUnsupported, "these are neither files nor folders: %s. Remove them and return again", some(s.odd))
	}
	changes := changesOf(m, s)
	ignored, err := ignoredFiles(ctx, dir, tree, changes)
	if err != nil {
		return nil, err
	}
	changes = slices.DeleteFunc(changes, func(c wire.CodeHandoffChange) bool {
		return ignored[c.File.Path] || c.Op == wire.CodeHandoffAdd && localSettings(c.File.Path)
	})
	if len(ignored) > 0 && !dropIgnored {
		names := make([]string, 0, len(ignored))
		for p := range ignored {
			names = append(names, p)
		}
		slices.Sort(names)
		return nil, refuse(wire.CodeHandoffIgnoredFiles, "%d new files that .gitignore leaves out would be deleted with the copy: %s. Return with drop_ignored when they are not needed", len(names), some(names))
	}
	if len(changes) > 0 && r.Grant.Access != wire.CodeHandoffEdit {
		return nil, refuse(wire.CodeHandoffDenied, "this handoff is read-only, but %d files changed; no change is taken back", len(changes))
	}
	ret := wire.CodeHandoffReturn{Version: wire.CodeHandoffManifestVersion, Grant: r.Grant, Commit: m.Commit,
		ManifestDigest: r.ManifestDigest, Changes: changes}
	// The source checks again, and is the one that counts; checking here tells the Agent while it can still mend it.
	if err := checkReturn(&ret, r, m, ""); err != nil {
		return nil, err
	}
	out, err := newArchive(filepath.Join(dir, outgoingName))
	if err != nil {
		return nil, err
	}
	defer out.abortUnless(&err)
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	total := int64(0)
	for _, c := range changes {
		if c.Op == wire.CodeHandoffDelete {
			continue
		}
		var data []byte
		if data, err = root.ReadFile(c.File.Path); err != nil {
			return nil, err
		}
		if hashBytes(data) != c.File.SHA256 {
			err = fmt.Errorf("%q changed while it was read; try again", c.File.Path)
			return nil, err
		}
		if err = out.blob(data); err != nil {
			return nil, err
		}
		total += c.File.Size
	}
	pkg = &wire.CodeHandoffPackage{ID: r.Grant.ID, ManifestDigest: r.ManifestDigest, Commit: m.Commit, Files: len(changes), Changed: len(changes),
		Bytes: total, ContentDigest: s.digest(), Omitted: len(ignored)}
	pkg.Size, pkg.SHA256, err = out.finish(ret)
	return pkg, err
}

// ignoredFiles are the new files the copy's own .gitignore files leave out, as Git reads them. Without Git here none
// is known to be, and all of them go back.
func ignoredFiles(ctx context.Context, dir, tree string, changes []wire.CodeHandoffChange) (map[string]bool, error) {
	var in strings.Builder
	for _, c := range changes {
		if c.Op == wire.CodeHandoffAdd {
			in.WriteString(c.File.Path + "\x00")
		}
	}
	if _, err := exec.LookPath("git"); err != nil || in.Len() == 0 {
		return nil, nil
	}
	gitDir := filepath.Join(dir, "ignore.git")
	defer os.RemoveAll(gitDir)
	os.RemoveAll(gitDir)
	if _, err := git(ctx, dir, nil, nil, "init", "--quiet", "--bare", "--template=", gitDir); err != nil {
		return nil, err
	}
	out, err := git(ctx, tree, strings.NewReader(in.String()), []string{"GIT_DIR=" + gitDir, "GIT_WORK_TREE=" + tree, "GIT_LITERAL_PATHSPECS=0"},
		"check-ignore", "-z", "--stdin", "--no-index")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 { // none is ignored
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ignored := map[string]bool{}
	for p := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		ignored[p] = true
	}
	return ignored, nil
}

// Reopen gives a collected copy back after the source refused its changes.
func (k *Keeper) Reopen(_ context.Context, req wire.CodeHandoffRef) (*wire.CodeHandoffState, error) {
	release, err := k.lock(sideWork, req.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(sideWork, req.ID)
	if err != nil {
		return nil, err
	}
	if r.Phase == wire.CodeHandoffFrozen {
		dir, err := k.mustDir(r)
		if err != nil {
			return nil, err
		}
		if err := k.thaw(r, dir); err != nil {
			return nil, err
		}
	}
	return k.state(r), nil
}

// Status answers where this node's side stands.
func (k *Keeper) Status(_ context.Context, req wire.CodeHandoffRef) (*wire.CodeHandoffState, error) {
	if !req.ID.Valid() {
		return nil, refuse(wire.CodeHandoffUnknown, "invalid handoff id")
	}
	r, err := k.load(k.sideOf(req.ID), req.ID)
	if err != nil {
		return nil, err
	}
	return k.state(r), nil
}

func (k *Keeper) state(r *record) *wire.CodeHandoffState {
	s := &wire.CodeHandoffState{Phase: r.Phase, Unreturned: r.Unreturned, Running: len(r.ToStop)}
	if r.Side == sideWork && r.Phase == wire.CodeHandoffActive {
		s.Path = filepath.Join(k.dir(sideWork, r.Grant.ID), r.Tree)
	}
	return s
}
