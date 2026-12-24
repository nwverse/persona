package codehandoff

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// Apply checks the package that came back against this node's own record of what was sent and writes its changes as one
// commit on a new branch, with Git's plumbing: the work tree, the index and every other branch stay as they are, no
// hook runs and nothing is pushed. It answers only after reading the stored commit back.
func (k *Keeper) Apply(ctx context.Context, req wire.CodeHandoffApplyRequest) (*wire.CodeHandoffApplied, error) {
	id := req.Grant.ID
	release, err := k.lock(sideSource, id)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(sideSource, id)
	if err != nil {
		return nil, err
	}
	switch {
	case !sameGrant(r.Grant, req.Grant):
		return nil, refuse(wire.CodeHandoffMismatch, "the return is for another task, computer or grant")
	case r.Grant.Access != wire.CodeHandoffEdit:
		return nil, refuse(wire.CodeHandoffDenied, "this handoff is read-only: no change is taken back")
	case req.ManifestDigest != r.ManifestDigest || r.ManifestDigest == "":
		return nil, refuse(wire.CodeHandoffMismatch, "the return was made from other files than were sent")
	case r.Applied != nil && r.AppliedSHA256 == req.SHA256:
		return r.Applied, nil
	case r.Applied != nil || r.Phase != wire.CodeHandoffActive:
		return nil, refuse(wire.CodeHandoffClosed, "the changes of this handoff were already taken back")
	}
	dir, err := k.mustDir(r)
	if err != nil {
		return nil, err
	}
	incoming := filepath.Join(dir, incomingName)
	if err := checkIncoming(incoming, r, req.SHA256); err != nil {
		return nil, err
	}
	manifest, err := k.loadManifest(r)
	if err != nil {
		return nil, err
	}
	var ret wire.CodeHandoffReturn
	if err := readList(ctx, incoming, r.Grant.MaxBytes, &ret); err != nil {
		return nil, err
	}
	src, err := openRepo(ctx, r.Root)
	if err != nil {
		return nil, err
	}
	if src.root != r.Root {
		return nil, refuse(wire.CodeHandoffMismatch, "the repository is no longer where the files were taken from")
	}
	if err := checkReturn(&ret, r, manifest, src.hooks); err != nil {
		return nil, err
	}
	if base, err := src.commit(ctx, manifest.Commit); err != nil || base != manifest.Commit {
		return nil, refuse(wire.CodeHandoffMismatch, "the repository no longer has the commit that was sent")
	}
	applied, err := src.store(ctx, dir, incoming, &ret)
	if err != nil {
		return nil, err
	}
	head, err := src.commit(ctx, "HEAD")
	applied.BaseMoved = err != nil || head != manifest.Commit
	r.Applied, r.AppliedSHA256 = applied, req.SHA256
	if err := k.save(r); err != nil {
		return nil, err
	}
	return applied, nil
}

// checkReturn holds a return to what was sent: the same grant, commit and list, and only paths inside the folders that
// were neither left out nor protected.
func checkReturn(ret *wire.CodeHandoffReturn, r *record, m *wire.CodeHandoffManifest, hooks string) error {
	switch {
	case ret.Version != wire.CodeHandoffManifestVersion:
		return refuse(wire.CodeHandoffUnsupported, "the return has format %d, which this computer does not know", ret.Version)
	case !sameGrant(ret.Grant, r.Grant):
		return refuse(wire.CodeHandoffMismatch, "the return is for another task, computer or grant")
	case ret.Commit != m.Commit || ret.ManifestDigest != r.ManifestDigest:
		return refuse(wire.CodeHandoffMismatch, "the return was made from another commit than was sent")
	case len(ret.Changes) > wire.CodeHandoffMaxFiles:
		return refuse(wire.CodeHandoffTooLarge, "%d changed files are over the %d a handoff takes", len(ret.Changes), wire.CodeHandoffMaxFiles)
	}
	sent := make(map[string]wire.CodeHandoffFile, len(m.Files))
	after := make(map[string]bool, len(m.Files)) // the paths the folders hold once the return is applied
	for _, f := range m.Files {
		sent[f.Path], after[f.Path] = f, true
	}
	for _, p := range r.Omitted {
		after[p] = true
	}
	// Every file and folder by the name some system takes it for: a second spelling is the same file there.
	folded, there := map[string]string{}, map[string]bool{}
	for p := range after {
		for ; p != "."; p = path.Dir(p) {
			there[p] = true
			folded[foldPath(p)] = p
		}
	}
	total, last := int64(0), ""
	for _, c := range ret.Changes {
		f := c.File
		if err := checkPath(f.Path); err != nil {
			return err
		}
		if f.Path <= last {
			return badPath(f.Path, "the list is out of order or names it twice")
		}
		last = f.Path
		if !withinAny(f.Path, m.Dirs) {
			return badPath(f.Path, "it is outside the folders that were handed off")
		}
		if protected(f.Path, hooks) || slices.Contains(r.Omitted, f.Path) {
			return badPath(f.Path, "it was not sent, so it cannot be changed")
		}
		was, had := sent[f.Path]
		if c.Op == wire.CodeHandoffDelete {
			if !had || f != (wire.CodeHandoffFile{Path: f.Path}) {
				return badPath(f.Path, "it was not sent, so it cannot be deleted")
			}
			delete(after, f.Path)
			continue
		}
		if c.Op != wire.CodeHandoffAdd && c.Op != wire.CodeHandoffModify || had != (c.Op == wire.CodeHandoffModify) {
			return badPath(f.Path, "the change does not fit what was sent")
		}
		if f.Mode != modeFile && f.Mode != modeExec || f.Target != "" || had && was.Mode == modeLink {
			return refuse(wire.CodeHandoffUnsupported, "%q: a new or changed link is not taken back", f.Path)
		}
		if f.Size < 0 || len(f.SHA256) != 64 {
			return refuse(wire.CodeHandoffMismatch, "%q has no size and hash", f.Path)
		}
		if total += f.Size; f.Size > r.Grant.MaxBytes || total > r.Grant.MaxBytes {
			return refuse(wire.CodeHandoffTooLarge, "the changes are over the %d MB limit", r.Grant.MaxBytes>>20)
		}
		for p := f.Path; p != "."; p = path.Dir(p) {
			if other, ok := folded[foldPath(p)]; ok && other != p && !there[p] { // the commit itself may hold both
				return badPath(f.Path, "it is another spelling of "+strconv.Quote(other))
			}
			folded[foldPath(p)] = p
		}
		after[f.Path] = true
	}
	// A file where a kept path needs a folder (or below a link) would drop or redirect files nobody named.
	for _, c := range ret.Changes {
		if c.Op == wire.CodeHandoffDelete {
			continue
		}
		for d := path.Dir(c.File.Path); d != "."; d = path.Dir(d) {
			if after[d] {
				return badPath(c.File.Path, "a file or link is where its folder should be")
			}
		}
	}
	for p := range after {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if after[d] {
				return badPath(d, "it would replace a folder that still holds files")
			}
		}
	}
	return nil
}

// store writes ret's changes on top of its commit and names the result the handoff's branch.
func (r *repo) store(ctx context.Context, dir, incoming string, ret *wire.CodeHandoffReturn) (*wire.CodeHandoffApplied, error) {
	id := ret.Grant.ID
	if len(ret.Changes) == 0 {
		return &wire.CodeHandoffApplied{Commit: ret.Commit}, nil
	}
	ids, err := r.writeBlobs(ctx, dir, incoming, ret)
	if err != nil {
		return nil, err
	}
	index := filepath.Join(dir, "index")
	defer os.Remove(index)
	os.Remove(index)
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err := git(ctx, r.root, nil, env, "read-tree", ret.Commit); err != nil {
		return nil, err
	}
	var in strings.Builder
	none := strings.Repeat("0", len(ret.Commit))
	for i, c := range ret.Changes {
		if c.Op == wire.CodeHandoffDelete {
			fmt.Fprintf(&in, "0 %s\t%s\x00", none, c.File.Path)
		} else {
			fmt.Fprintf(&in, "%s %s\t%s\x00", c.File.Mode, ids[i], c.File.Path)
		}
	}
	if _, err := git(ctx, r.root, strings.NewReader(in.String()), env, "update-index", "-z", "--index-info"); err != nil {
		return nil, err
	}
	tree, err := git(ctx, r.root, nil, env, "write-tree")
	if err != nil {
		return nil, err
	}
	tree = strings.TrimSpace(tree)
	branch, ref := id.Branch(), "refs/heads/"+id.Branch()
	commit, err := r.existing(ctx, ref, tree, ret.Commit)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		who := []string{"GIT_AUTHOR_NAME=Persona code handoff", "GIT_AUTHOR_EMAIL=code-handoff@persona.invalid",
			"GIT_COMMITTER_NAME=Persona code handoff", "GIT_COMMITTER_EMAIL=code-handoff@persona.invalid"}
		msg := fmt.Sprintf("Take back code handoff %s\n\n%d files changed on another computer. Review them before merging.\n", id, len(ret.Changes))
		out, err := git(ctx, r.root, strings.NewReader(msg), who, "commit-tree", tree, "-p", ret.Commit, "-F", "-")
		if err != nil {
			return nil, err
		}
		commit = strings.TrimSpace(out)
		if _, err := git(ctx, r.root, nil, nil, "update-ref", "--no-deref", ref, commit, none); err != nil {
			return nil, refuse(wire.CodeHandoffMismatch, "the branch %s could not be created: the repository already has one there", branch)
		}
	}
	if err := r.readBack(ctx, ref, commit, ids, ret); err != nil {
		return nil, err
	}
	return &wire.CodeHandoffApplied{Branch: branch, Commit: commit, Changed: len(ret.Changes)}, nil
}

// existing is the commit ref names when an earlier try that was cut short made it: exactly tree on top of base.
func (r *repo) existing(ctx context.Context, ref, tree, base string) (string, error) {
	commit, err := gitLine(ctx, r.root, "rev-parse", "--verify", "--quiet", ref)
	if err != nil || commit == "" {
		return "", nil // no such branch
	}
	got, err := gitLine(ctx, r.root, "show", "-s", "--format=%T %P", "--no-show-signature", commit)
	if err != nil || got != tree+" "+base {
		return "", refuse(wire.CodeHandoffMismatch, "the repository already has another branch %s", strings.TrimPrefix(ref, "refs/heads/"))
	}
	return commit, nil
}

// writeBlobs stores the changed files' contents and returns their object ids by the change's index.
func (r *repo) writeBlobs(ctx context.Context, dir, incoming string, ret *wire.CodeHandoffReturn) ([]string, error) {
	changes := ret.Changes
	var with []int
	for i, c := range changes {
		if c.Op != wire.CodeHandoffDelete {
			with = append(with, i)
		}
	}
	ids := make([]string, len(changes))
	tmp, err := os.MkdirTemp(dir, "blobs-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	var paths strings.Builder
	n := 0
	if _, err := walkArchive(ctx, incoming, ret.Grant.MaxBytes, func(i int, size int64, rd io.Reader) error {
		if i >= len(with) {
			return badPackage(fmt.Errorf("more files than its list names"))
		}
		f, err := os.OpenFile(filepath.Join(tmp, strconv.Itoa(i)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := copyBlob(f, rd, size, changes[with[i]].File); err != nil {
			return err
		}
		n++
		paths.WriteString(filepath.ToSlash(f.Name()) + "\n")
		return f.Close()
	}); err != nil {
		return nil, err
	}
	if n != len(with) {
		return nil, badPackage(fmt.Errorf("fewer files than its list names"))
	}
	if n == 0 {
		return ids, nil
	}
	out, err := git(ctx, r.root, strings.NewReader(paths.String()), nil, "hash-object", "-w", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	got := strings.Fields(out)
	if len(got) != n {
		return nil, fmt.Errorf("git hash-object stored %d of %d files", len(got), n)
	}
	for j, i := range with {
		ids[i] = got[j]
	}
	return ids, nil
}

// readBack proves from the repository itself that the branch holds the return and nothing else: its difference from the
// commit that was sent is exactly the changes, and every stored file has the hash the other computer computed.
func (r *repo) readBack(ctx context.Context, ref, commit string, ids []string, ret *wire.CodeHandoffReturn) error {
	wrong := refuse(wire.CodeHandoffMismatch, "the stored branch does not match what came back")
	if got, err := gitLine(ctx, r.root, "rev-parse", "--verify", ref); err != nil || got != commit {
		return wrong
	}
	out, err := git(ctx, r.root, nil, nil, "diff-tree", "-r", "-z", "--no-renames", "--no-ext-diff", "--full-index", "--raw", ret.Commit, commit)
	if err != nil {
		return err
	}
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields) != 2*len(ret.Changes) {
		return wrong
	}
	stored := make(map[string][]string, len(ret.Changes))
	for i := 0; i < len(fields); i += 2 {
		stored[fields[i+1]] = strings.Fields(fields[i]) // :old-mode new-mode old-id new-id status
	}
	objs, err := r.objects(ctx)
	if err != nil {
		return err
	}
	defer objs.close()
	for i, c := range ret.Changes {
		f := stored[c.File.Path]
		if len(f) != 5 {
			return wrong
		}
		if c.Op == wire.CodeHandoffDelete {
			if f[4] != "D" {
				return wrong
			}
			continue
		}
		if f[1] != c.File.Mode || f[3] != ids[i] {
			return wrong
		}
		data, err := objs.blob(ids[i], c.File.Size)
		if err != nil {
			return err
		}
		if hashBytes(data) != c.File.SHA256 {
			return wrong
		}
	}
	return nil
}
