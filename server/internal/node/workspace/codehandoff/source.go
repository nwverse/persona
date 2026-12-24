package codehandoff

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

const namesShown = 10

// some names the first few, quoted: a name can hold anything, and this text is read by people and Agents.
func some(names []string) string {
	shown := make([]string, 0, namesShown+1)
	for _, name := range names[:min(len(names), namesShown)] {
		shown = append(shown, strconv.Quote(name))
	}
	if len(names) > namesShown {
		shown = append(shown, "…")
	}
	return strings.Join(shown, ", ")
}

// lfsPointer starts the small text Git LFS keeps in place of a file.
const lfsPointer = "version https://git-lfs.github.com/spec/"

// Pack checks that this computer may send the files and packs them from the commit's objects: nothing of the work
// tree is read, so nothing uncommitted or untracked can go along and no filter runs. The same request again answers
// the package that is there.
func (k *Keeper) Pack(ctx context.Context, req wire.CodeHandoffPackRequest) (*wire.CodeHandoffPackage, error) {
	if err := k.checkGrant(req.Grant); err != nil {
		return nil, err
	}
	dirs, err := cleanDirs(req.Dirs, "folder")
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, refuse(wire.CodeHandoffPath, `name the folders to send ("." is the whole repository)`)
	}
	exclude, err := cleanDirs(req.Exclude, "exclusion")
	if err != nil {
		return nil, err
	}
	release, err := k.lock(sideSource, req.Grant.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	rec, err := k.load(sideSource, req.Grant.ID)
	if err == nil && rec.Phase == wire.CodeHandoffReceiving && sameGrant(rec.Grant, req.Grant) { // a stop cut the last try short
		if err = k.dropUnfinished(rec); err == nil {
			_, err = k.load(sideSource, req.Grant.ID)
		}
	}
	if err == nil {
		if !req.Check && rec.Phase == wire.CodeHandoffActive && sameGrant(rec.Grant, req.Grant) && rec.Out != nil && rec.Out.Commit == req.Commit &&
			slices.Equal(rec.Out.Dirs, dirs) && rec.Root == req.Repository {
			return rec.Out, nil // the same call again, whether or not the remote answers just now
		}
		return nil, refuse(wire.CodeHandoffMismatch, "handoff %s was already packed for something else", req.Grant.ID)
	}
	if refusalCode(err) != wire.CodeHandoffUnknown {
		return nil, err
	}
	src, remote, err := k.source(ctx, req)
	if err != nil {
		return nil, err
	}
	commit, err := src.commit(ctx, req.Commit)
	if err != nil {
		return nil, err
	}
	manifest := &wire.CodeHandoffManifest{Version: wire.CodeHandoffManifestVersion, Grant: req.Grant,
		Repository: filepath.Base(src.root), Commit: commit, Dirs: dirs}
	entries, omitted, err := src.pick(ctx, manifest, exclude)
	if err != nil {
		return nil, err
	}
	var out *archiveWriter
	rec = &record{Side: sideSource, Grant: req.Grant, Phase: wire.CodeHandoffReceiving, Root: src.root, Omitted: omitted}
	if !req.Check {
		defer func() {
			if err != nil {
				_ = k.dropUnfinished(rec)
			}
		}()
		if err = k.makeDir(rec); err != nil {
			return nil, err
		}
		if out, err = newArchive(filepath.Join(k.dir(sideSource, req.Grant.ID), outgoingName)); err != nil {
			return nil, err
		}
		defer out.abortUnless(&err)
	}
	total, err := src.fill(ctx, manifest, entries, out)
	if err != nil {
		return nil, err
	}
	if err = checkManifest(manifest); err != nil {
		return nil, err
	}
	pkg := &wire.CodeHandoffPackage{ID: req.Grant.ID, ManifestDigest: manifest.Digest(), Root: src.root, Commit: commit, Remote: remote, Dirs: dirs,
		Files: len(manifest.Files), Bytes: total, Omitted: len(omitted), OmittedNames: omitted[:min(len(omitted), namesShown)]}
	if req.Check {
		return pkg, nil
	}
	if pkg.Size, pkg.SHA256, err = out.finish(manifest); err != nil {
		return nil, err
	}
	rec.Phase, rec.Out, rec.ManifestDigest = wire.CodeHandoffActive, pkg, pkg.ManifestDigest
	if err = writeJSON(k.manifestPath(sideSource, req.Grant.ID), manifest); err != nil {
		return nil, err
	}
	if err = k.save(rec); err != nil {
		return nil, err
	}
	return pkg, nil
}

// dropUnfinished removes what a pack that did not finish left on the source, with its record.
func (k *Keeper) dropUnfinished(r *record) error {
	dir, ok, err := k.ownDir(r)
	if err != nil {
		return err
	}
	if ok {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	for _, p := range []string{k.manifestPath(r.Side, r.Grant.ID), k.recordPath(r.Side, r.Grant.ID)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// abortUnless removes the archive of a pack that failed.
func (w *archiveWriter) abortUnless(err *error) {
	if *err != nil {
		w.abort()
	}
}

// source is the repository req names, once this computer and the caller are shown to have access to it.
func (k *Keeper) source(ctx context.Context, req wire.CodeHandoffPackRequest) (src *repo, remote string, err error) {
	src, err = openRepo(ctx, req.Repository)
	if err != nil {
		return nil, "", err
	}
	for _, p := range []string{src.root, src.common} {
		if err := k.deps.MayRead(p); err != nil {
			return nil, "", refuse(wire.CodeHandoffNoAccess, "%s is not open to handoffs: %v", src.root, err)
		}
	}
	if req.Within != "" {
		own, err := openRepo(ctx, req.Within)
		if err != nil || own.common != src.common {
			return nil, "", refuse(wire.CodeHandoffNoAccess, "an Agent can hand off only the repository it works in")
		}
	}
	remote, err = src.canRead(ctx)
	return src, remote, err
}

// pick lists the commit's files under the manifest's folders, and those of them that are left out.
func (r *repo) pick(ctx context.Context, m *wire.CodeHandoffManifest, exclude []string) (picked []treeEntry, omitted []string, err error) {
	all, err := r.list(ctx, m.Commit)
	if err != nil {
		return nil, nil, err
	}
	used, excluded := make([]bool, len(m.Dirs)), make([]bool, len(exclude))
	var secrets, repos []string
	total := int64(0)
	for _, e := range all {
		if !withinAny(e.path, m.Dirs) {
			continue
		}
		for i, d := range m.Dirs {
			used[i] = used[i] || within(e.path, d)
		}
		for i, x := range exclude {
			excluded[i] = excluded[i] || within(e.path, x)
		}
		if withinAny(e.path, exclude) || protected(e.path, r.hooks) {
			omitted = append(omitted, e.path)
			continue
		}
		if err := checkPath(e.path); err != nil {
			return nil, nil, err
		}
		switch {
		case e.mode == modeRepo:
			repos = append(repos, e.path)
		case secretName(e.path):
			secrets = append(secrets, e.path)
		}
		total += e.size
		picked = append(picked, e)
	}
	if i := slices.Index(used, false); i >= 0 {
		return nil, nil, refuse(wire.CodeHandoffPath, "the commit has nothing at %q", m.Dirs[i])
	}
	if i := slices.Index(excluded, false); i >= 0 { // a misspelled exclusion would send what it was meant to hold back
		return nil, nil, refuse(wire.CodeHandoffPath, "the exclusion %q matches nothing in those folders", exclude[i])
	}
	switch {
	case len(repos) > 0:
		return nil, nil, refuse(wire.CodeHandoffUnsupported, "submodules are not supported yet: %s. Exclude them or name other folders", some(repos))
	case len(secrets) > 0:
		return nil, nil, secretRefusal(secrets)
	case len(picked) == 0:
		return nil, nil, refuse(wire.CodeHandoffPath, "nothing is left to send")
	case len(picked) > wire.CodeHandoffMaxFiles:
		return nil, nil, refuse(wire.CodeHandoffTooLarge, "%d files are over the %d a handoff takes; name fewer folders", len(picked), wire.CodeHandoffMaxFiles)
	case total > m.Grant.MaxBytes:
		return nil, nil, refuse(wire.CodeHandoffTooLarge, "%d MB are over the %d MB limit; name fewer folders", total>>20, m.Grant.MaxBytes>>20)
	}
	slices.SortFunc(picked, func(a, b treeEntry) int { return strings.Compare(a.path, b.path) })
	slices.Sort(omitted)
	m.Omitted = len(omitted)
	return picked, omitted, nil
}

func secretRefusal(names []string) error {
	return refuse(wire.CodeHandoffSecret, "these files look like credentials, so nothing was sent: %s. Exclude them if the work does not need them", some(names))
}

// fill reads every file, checks its content and writes it to out (nil only checks).
func (r *repo) fill(ctx context.Context, m *wire.CodeHandoffManifest, entries []treeEntry, out *archiveWriter) (int64, error) {
	objs, err := r.objects(ctx)
	if err != nil {
		return 0, err
	}
	defer objs.close()
	var secrets, pointers []string
	total := int64(0)
	for _, e := range entries {
		data, err := objs.blob(e.object, m.Grant.MaxBytes)
		if err != nil {
			return 0, err
		}
		f := wire.CodeHandoffFile{Path: e.path, Mode: e.mode, Size: int64(len(data)), SHA256: hashBytes(data)}
		if e.mode == modeLink {
			f.Target = string(data)
		}
		if bytes.HasPrefix(data, []byte(lfsPointer)) {
			pointers = append(pointers, e.path)
		}
		if secretContent(data) {
			secrets = append(secrets, e.path)
		}
		total += f.Size
		m.Files = append(m.Files, f)
		if out != nil {
			if err := out.blob(data); err != nil {
				return 0, err
			}
		}
	}
	if len(pointers) > 0 {
		return 0, refuse(wire.CodeHandoffUnsupported, "Git LFS files are not supported yet: %s. Exclude them or name other folders", some(pointers))
	}
	if len(secrets) > 0 {
		return 0, secretRefusal(secrets)
	}
	return total, nil
}

// sideOf is which side of the handoff this node keeps.
func (k *Keeper) sideOf(id wire.CodeHandoffID) string {
	if id.Valid() {
		if _, err := os.Lstat(k.recordPath(sideSource, id)); err == nil {
			return sideSource
		}
	}
	return sideWork
}

// Read answers a piece of the package this node prepared.
func (k *Keeper) Read(_ context.Context, req wire.CodeHandoffReadRequest) (*wire.CodeHandoffChunk, error) {
	if !req.ID.Valid() {
		return nil, refuse(wire.CodeHandoffUnknown, "invalid handoff id")
	}
	r, err := k.load(k.sideOf(req.ID), req.ID)
	if err != nil {
		return nil, err
	}
	if r.Out == nil || r.Out.SHA256 != req.SHA256 {
		return nil, refuse(wire.CodeHandoffMismatch, "this is not the package that was prepared")
	}
	if req.Offset < 0 || req.Offset > r.Out.Size {
		return nil, refuse(wire.CodeHandoffMismatch, "there is nothing at that place of the package")
	}
	dir, err := k.mustDir(r)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, outgoingName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, min(wire.CodeHandoffChunkBytes, r.Out.Size-req.Offset))
	if _, err := f.ReadAt(data, req.Offset); err != nil && err != io.EOF {
		return nil, err
	}
	return &wire.CodeHandoffChunk{Data: data}, nil
}

// Receive takes a piece of the other computer's package. It appends only at the end of what it has and answers how much
// that is, so a dropped transfer goes on and a repeated piece changes nothing.
func (k *Keeper) Receive(_ context.Context, req wire.CodeHandoffReceiveRequest) (*wire.CodeHandoffReceived, error) {
	id, side := req.Grant.ID, k.sideOf(req.Grant.ID)
	if len(req.SHA256) != 64 || req.Size <= 0 || req.Size > req.Grant.MaxBytes+maxListSize || len(req.Data) > wire.CodeHandoffChunkBytes {
		return nil, refuse(wire.CodeHandoffTooLarge, "the package is over the size limit")
	}
	release, err := k.lock(side, id)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(side, id)
	switch {
	case side == sideWork && refusalCode(err) == wire.CodeHandoffUnknown:
		if err := k.checkGrant(req.Grant); err != nil {
			return nil, err
		}
		r = &record{Side: side, Grant: req.Grant, Phase: wire.CodeHandoffReceiving, InSize: req.Size, InSHA256: req.SHA256}
	case err != nil:
		return nil, err
	}
	if !sameGrant(r.Grant, req.Grant) {
		return nil, refuse(wire.CodeHandoffMismatch, "the package is for another task, computer or grant")
	}
	switch {
	case side == sideWork && r.Phase == wire.CodeHandoffActive && r.InSHA256 == req.SHA256:
		return &wire.CodeHandoffReceived{Have: r.InSize}, nil // opened already
	case side == sideWork && r.Phase != wire.CodeHandoffReceiving, r.Phase == wire.CodeHandoffPurgedNow, r.Phase == wire.CodeHandoffPurging:
		return nil, closedRefusal(r)
	case side == sideWork && !k.now().Before(r.Grant.ExpiresAt):
		return nil, refuse(wire.CodeHandoffExpired, "the handoff has expired")
	case side == sideSource && r.Grant.Access != wire.CodeHandoffEdit:
		return nil, refuse(wire.CodeHandoffDenied, "this handoff is read-only: no change is taken back")
	case side == sideSource && r.Applied != nil && r.AppliedSHA256 != req.SHA256:
		return nil, refuse(wire.CodeHandoffClosed, "the changes of this handoff were already taken back")
	case r.Phase == wire.CodeHandoffReceiving:
		if err := k.makeDir(r); err != nil {
			return nil, err
		}
	}
	dir, err := k.mustDir(r)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, incomingName)
	if r.InSHA256 != req.SHA256 || r.InSize != req.Size { // another package than the one begun: start it over
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		r.InSHA256, r.InSize = req.SHA256, req.Size
		if err := k.save(r); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	have := st.Size()
	if req.Offset == have && len(req.Data) > 0 {
		if have+int64(len(req.Data)) > r.InSize {
			return nil, refuse(wire.CodeHandoffTooLarge, "the package is longer than announced")
		}
		if _, err := f.WriteAt(req.Data, have); err != nil {
			return nil, err
		}
		have += int64(len(req.Data))
	}
	return &wire.CodeHandoffReceived{Have: have}, f.Close()
}

func closedRefusal(r *record) error {
	if r.Reason == wire.CodeHandoffExpired {
		return refuse(wire.CodeHandoffExpired, "the handoff has expired; its files are closed")
	}
	return refuse(wire.CodeHandoffClosed, "the handoff is closed; its files are no longer available")
}
