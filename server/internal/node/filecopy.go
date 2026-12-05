package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Copying files and folders from the phone (#5830, docs/protocol/protocol.md "Changing files"): into a folder the home
// takes (writeguard.go), named as moveFiles names a move (a taken name refuses the whole copy before anything is copied,
// keep makes "name 2.ext", replace puts the one there in the trash first and never replaces a folder). Folders are copied
// whole, links as links (never followed), permissions kept; what the read guard refuses (keys, credentials) is left out.
// Duplicate is a copy into the same folder with keep.

func (n *Node) copyFiles(ctx context.Context, paths []string, cwd, dir, conflict string, report *fileOperationReporter) (map[string]any, error) {
	switch conflict {
	case "", proto.UploadConflictReplace, proto.UploadConflictKeep:
	default:
		return nil, fmt.Errorf("unknown conflict %q", conflict)
	}
	if len(paths) == 0 {
		return nil, errors.New("no paths")
	}
	_, realDir, err := n.writableDir(dir, cwd)
	if err != nil {
		return nil, err
	}
	shownDir := strings.TrimSpace(dir)
	if s := strings.TrimRight(shownDir, "/"); s != "" {
		shownDir = s
	}
	type source struct {
		shown, real string
		info        os.FileInfo
	}
	sources := make([]source, 0, len(paths))
	names := map[string]bool{}
	for _, p := range paths {
		real, err := n.readEntry(p, cwd)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(longPath(real))
		if err != nil {
			return nil, err
		}
		if !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s can't be copied", filepath.Base(real))
		}
		if info.IsDir() && (realDir == real || strings.HasPrefix(realDir, real+string(filepath.Separator))) {
			return nil, fmt.Errorf("%s can't be copied into itself", p)
		}
		name := filepath.Base(real)
		if err := n.writableTree(filepath.Join(realDir, name)); err != nil {
			return nil, err
		}
		if names[fold(name)] && conflict != proto.UploadConflictKeep {
			return nil, errExists(name)
		}
		names[fold(name)] = true
		if _, err := os.Lstat(filepath.Join(realDir, name)); err == nil && conflict == "" {
			return nil, errExists(name)
		}
		sources = append(sources, source{shown: strings.TrimSpace(p), real: real, info: info})
	}
	// Everything counted first: a copy too big is refused before a byte is written.
	files, total := 0, int64(0)
	for _, s := range sources {
		err := filepath.WalkDir(s.real, func(path string, d fs.DirEntry, err error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				if d != nil && d.IsDir() && path != s.real {
					return filepath.SkipDir
				}
				return err
			}
			if n.offLimitsResolved(path) != nil {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if files++; files > maxZipFiles {
				return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to copy", maxZipFiles)}
			}
			if d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					if total += info.Size(); total > maxZipBytes {
						return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to copy", maxZipBytes>>30)}
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	report.totals(files, total)
	copied := make([]map[string]string, 0, len(sources))
	for _, s := range sources {
		final, err := n.copyOne(ctx, s.real, s.info, realDir, conflict, report)
		if err != nil {
			return nil, err
		}
		copied = append(copied, map[string]string{"from": s.shown, "to": inFolder(shownDir, final)})
	}
	if n.logger != nil {
		n.logger.Printf("copied from the phone: %d into %s", len(copied), realDir)
	}
	return map[string]any{"copied": copied}, nil
}

// copyOne copies real into dir under its name, or as conflict says when the name is taken; the name it got.
func (n *Node) copyOne(ctx context.Context, real string, info os.FileInfo, dir, conflict string, report *fileOperationReporter) (string, error) {
	baseName := filepath.Base(real)
	name := baseName
	to := filepath.Join(dir, name)
	if err := n.writableTree(to); err != nil {
		return "", err
	}
	dirInfo, err := os.Lstat(longPath(dir))
	if err != nil {
		return "", err
	}
	dstParent, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer dstParent.Close()
	if dstParentSt, err := dstParent.Stat("."); err != nil || !dstParentSt.IsDir() || !os.SameFile(dirInfo, dstParentSt) {
		if err != nil {
			return "", err
		}
		return "", errFileChanged
	}
	stem, ext := splitName(baseName)
	if info.IsDir() {
		stem, ext = baseName, ""
	}
	nextKeepIndex := 2
	pickKeep := func() (string, string, error) {
		for ; nextKeepIndex < 1000; nextKeepIndex++ {
			candidate := fmt.Sprintf("%s %d%s", stem, nextKeepIndex, ext)
			dst := filepath.Join(dir, candidate)
			if _, err := dstParent.Lstat(candidate); errors.Is(err, fs.ErrNotExist) && n.writableTree(dst) == nil {
				nextKeepIndex++
				return candidate, dst, nil
			}
		}
		return "", "", errExists(baseName)
	}
	var replaced string // the trash id of an existing destination, put back if this copy fails
	if st, err := dstParent.Lstat(name); err == nil {
		switch conflict {
		case proto.UploadConflictReplace:
			if st.IsDir() || info.IsDir() || to == real {
				return "", errExists(name)
			}
			replaced, err = n.toTrash(to, to)
			if err != nil {
				return "", err
			}
		case proto.UploadConflictKeep:
			var perr error
			name, to, perr = pickKeep()
			if perr != nil {
				return "", perr
			}
		default:
			return "", errExists(name)
		}
	}
	for {
		if hook := n.copyBeforeTreeHook; hook != nil {
			hook()
		}
		createdInfo, collided, err := n.copyTreeIntoRoot(ctx, real, dstParent, name, to, report)
		if err == nil {
			if createdInfo == nil {
				// Top-level non-regular source (FIFO/device/socket): never strand a trashed destination or claim copy succeeded.
				if replaced != "" {
					if _, rerr := n.restoreFiles([]string{replaced}); rerr != nil {
						return "", copyReplaceRestoreError(name, replaced, fmt.Errorf("%s can't be copied", baseName), rerr, false)
					}
				}
				return "", fmt.Errorf("%s can't be copied", baseName)
			}
			return name, nil
		}
		if createdInfo != nil {
			removeTreeForceInRoot(dstParent, name, createdInfo) // only remove the exact inode this copy created
		}
		if collided && conflict == proto.UploadConflictKeep {
			var perr error
			name, to, perr = pickKeep()
			if perr != nil {
				return "", perr
			}
			continue
		}
		if replaced != "" {
			// A failed or cancelled replace must not lose the file that was already there (#6113).
			if _, rerr := n.restoreFiles([]string{replaced}); rerr != nil {
				return "", copyReplaceRestoreError(name, replaced, err, rerr, collided)
			}
		}
		if collided {
			return "", errExists(name)
		}
		return "", err
	}
}

// isCopyExistCollisionInRoot reports whether a destination-creation failure (Symlink, Mkdir, or O_CREATE|O_EXCL OpenFile)
// was caused by an entry already existing at name inside parent (including EISDIR / Windows access errors on existing dirs).
func isCopyExistCollisionInRoot(err error, parent *os.Root, name string) bool {
	if errors.Is(err, fs.ErrExist) {
		return true
	}
	if _, lerr := parent.Lstat(name); lerr == nil {
		return true
	}
	return false
}

func copyReplaceRestoreError(name, trashID string, cause, restoreErr error, collided bool) error {
	data, _ := json.Marshal(map[string]any{
		"name":    name,
		"trashed": []map[string]string{{"path": name, "trash_id": trashID}},
	})
	if collided {
		return &rpc.Error{
			Code:    proto.CodeExists,
			Message: fmt.Sprintf("%s already exists; the previous %s is in the trash and could not be put back: %v", name, name, restoreErr),
			Data:    data,
		}
	}
	return &rpc.Error{
		Message: fmt.Sprintf("%v; %s is in the trash and could not be put back: %v", cause, name, restoreErr),
		Data:    data,
	}
}

// removeTreeForceInRoot removes a partially created copy tree inside a pinned os.Root only if name still
// matches expected's inode, relaxing read-only directory modes through verified directory roots first so
// copied 0555 subdirectories do not leak on rollback or follow symlinks.
func removeTreeForceInRoot(parent *os.Root, name string, expected os.FileInfo) {
	cur, err := parent.Lstat(name)
	if err != nil || !os.SameFile(expected, cur) {
		return
	}
	if parent.RemoveAll(name) == nil {
		return
	}
	relaxTreeModesInRoot(parent, name, expected)
	if cur, err := parent.Lstat(name); err == nil && os.SameFile(expected, cur) {
		_ = parent.RemoveAll(name)
	}
}

func relaxTreeModesInRoot(parent *os.Root, name string, expected os.FileInfo) {
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() {
		return
	}
	if expected != nil && !os.SameFile(expected, info) {
		return
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return
	}
	defer sub.Close()
	if st, err := sub.Stat("."); err != nil || !st.IsDir() || !os.SameFile(info, st) {
		return
	}
	_ = sub.Chmod(".", 0o700)
	dirF, err := sub.Open(".")
	if err != nil {
		return
	}
	ents, err := dirF.ReadDir(-1)
	_ = dirF.Close()
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() {
			relaxTreeModesInRoot(sub, e.Name(), nil)
		}
	}
}

// copyTreeIntoRoot copies from to the free name dstName inside the pinned dstParent root: a file with its permissions,
// a folder whole via pinned os.Root handles, a link as a link. createdInfo is non-nil iff this call created dstName
// with verified identity, and collided reports whether one of the destination-creation calls failed because dstName already exists.
func (n *Node) copyTreeIntoRoot(ctx context.Context, from string, dstParent *os.Root, dstName, to string, report *fileOperationReporter) (createdInfo os.FileInfo, collided bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(longPath(from))
	if err != nil {
		return nil, false, err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return nil, false, err
		}
		if err := dstParent.Symlink(target, dstName); err != nil {
			return nil, isCopyExistCollisionInRoot(err, dstParent, dstName), err
		}
		report.fileDone()
		if ci, lerr := dstParent.Lstat(dstName); lerr == nil {
			return ci, false, nil
		}
		return info, false, nil
	case info.IsDir():
		// Pin the source directory via os.Root and verify inode identity against Lstat so a mid-copy symlink swap
		// cannot redirect child opens into a guarded directory.
		srcRoot, err := os.OpenRoot(from)
		if err != nil {
			return nil, false, err
		}
		defer srcRoot.Close()
		srcSt, statErr := srcRoot.Stat(".")
		if statErr != nil || !srcSt.IsDir() || !os.SameFile(info, srcSt) {
			if statErr != nil {
				return nil, false, statErr
			}
			return nil, false, errFileChanged
		}
		if err := dstParent.Mkdir(dstName, info.Mode().Perm()|0o700); err != nil {
			return nil, isCopyExistCollisionInRoot(err, dstParent, dstName), err
		}
		dstRoot, err := dstParent.OpenRoot(dstName)
		if err != nil {
			return nil, false, err
		}
		defer dstRoot.Close()
		dstLstat, lerr := dstParent.Lstat(dstName)
		if lerr != nil {
			return nil, false, lerr
		}
		dstSt, serr := dstRoot.Stat(".")
		if serr != nil || !dstLstat.IsDir() || !os.SameFile(dstLstat, dstSt) {
			if serr != nil {
				return nil, false, serr
			}
			return nil, false, errFileChanged
		}
		if err := n.copyDirRoot(ctx, srcRoot, from, dstRoot, to, report); err != nil {
			return dstSt, false, err
		}
		if err := dstRoot.Chmod(".", info.Mode().Perm()); err != nil {
			return dstSt, false, err
		}
		report.fileDone()
		return dstSt, false, nil
	case info.Mode().IsRegular():
		// Open without blocking or following symlinks so a FIFO or symlink TOCTOU swap cannot hang or read secrets.
		src, err := openNoBlock(from)
		if err != nil {
			return nil, false, err
		}
		defer src.Close()
		fst, err := src.Stat()
		if err != nil {
			return nil, false, err
		}
		if !fst.Mode().IsRegular() || !os.SameFile(info, fst) {
			return nil, false, errFileChanged
		}
		dst, err := dstParent.OpenFile(dstName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
		if err != nil {
			return nil, isCopyExistCollisionInRoot(err, dstParent, dstName), err
		}
		dstInfo, _ := dst.Stat()
		if _, err := copyFileContents(ctx, dst, src, report); err != nil {
			_ = dst.Close()
			return dstInfo, false, err
		}
		if err := dst.Chmod(info.Mode().Perm()); err != nil {
			_ = dst.Close()
			return dstInfo, false, err
		}
		if err := dst.Close(); err != nil {
			return dstInfo, false, err
		}
		report.fileDone()
		if dstInfo != nil {
			return dstInfo, false, nil
		}
		return info, false, nil
	}
	report.fileDone()
	return nil, false, nil // sockets, devices, pipes: left out
}

func (n *Node) copyDirRoot(ctx context.Context, srcRoot *os.Root, srcFull string, dstRoot *os.Root, dstFull string, report *fileOperationReporter) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dirF, err := srcRoot.Open(".")
	if err != nil {
		return err
	}
	ents, err := dirF.ReadDir(-1)
	_ = dirF.Close()
	if err != nil {
		return err
	}
	slices.SortFunc(ents, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	for _, e := range ents {
		if err := n.copyDirEntryRoot(ctx, srcRoot, srcFull, dstRoot, dstFull, e.Name(), report); err != nil {
			return err
		}
	}
	return nil
}

func (n *Node) copyDirEntryRoot(ctx context.Context, srcRoot *os.Root, srcFull string, dstRoot *os.Root, dstFull, name string, report *fileOperationReporter) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	srcPath := filepath.Join(srcFull, name)
	if n.offLimitsResolved(srcPath) != nil {
		return nil
	}
	dstPath := filepath.Join(dstFull, name)
	if err := n.writableTree(dstPath); err != nil {
		return err
	}
	info, err := srcRoot.Lstat(name)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := srcRoot.Readlink(name)
		if err != nil {
			return err
		}
		if err := dstRoot.Symlink(target, name); err != nil {
			return err
		}
		report.fileDone()
		return nil
	case info.IsDir():
		childSrc, err := srcRoot.OpenRoot(name)
		if err != nil {
			return err
		}
		defer childSrc.Close()
		if fst, serr := childSrc.Stat("."); serr != nil || !fst.IsDir() || !os.SameFile(info, fst) {
			if serr != nil {
				return serr
			}
			return errFileChanged
		}
		if err := dstRoot.Mkdir(name, info.Mode().Perm()|0o700); err != nil {
			return err
		}
		childDst, err := dstRoot.OpenRoot(name)
		if err != nil {
			return err
		}
		defer childDst.Close()
		if dstLstat, lerr := dstRoot.Lstat(name); lerr != nil {
			return lerr
		} else if dstSt, serr := childDst.Stat("."); serr != nil || !dstLstat.IsDir() || !os.SameFile(dstLstat, dstSt) {
			if serr != nil {
				return serr
			}
			return errFileChanged
		}
		if err := n.copyDirRoot(ctx, childSrc, srcPath, childDst, dstPath, report); err != nil {
			return err
		}
		if err := childDst.Chmod(".", info.Mode().Perm()); err != nil {
			return err
		}
		report.fileDone()
		return nil
	case info.Mode().IsRegular():
		src, err := openNoBlockInRoot(srcRoot, name)
		if err != nil {
			return err
		}
		defer src.Close()
		fst, err := src.Stat()
		if err != nil {
			return err
		}
		if !fst.Mode().IsRegular() || !os.SameFile(info, fst) {
			return errFileChanged
		}
		dst, err := dstRoot.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
		if err != nil {
			return err
		}
		if _, err := copyFileContents(ctx, dst, src, report); err != nil {
			_ = dst.Close()
			return err
		}
		if err := dst.Chmod(info.Mode().Perm()); err != nil {
			_ = dst.Close()
			return err
		}
		if err := dst.Close(); err != nil {
			return err
		}
		report.fileDone()
		return nil
	}
	report.fileDone()
	return nil // sockets, devices, pipes: left out
}
