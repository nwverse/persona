package codehandoff

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// Shut stops the access to a copy and deletes nothing: its sessions are ended, it moves to a new name and its folders
// are shut. It says how many paths differ from what was sent, so nobody loses work without being told.
func (k *Keeper) Shut(ctx context.Context, req wire.CodeHandoffSealRequest) (*wire.CodeHandoffState, error) {
	release, err := k.lock(sideWork, req.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(sideWork, req.ID)
	if err != nil {
		return nil, err
	}
	if r.Phase == wire.CodeHandoffSealed || r.Phase == wire.CodeHandoffPurging || r.Phase == wire.CodeHandoffPurgedNow {
		return k.state(r), nil
	}
	if req.Reason != wire.CodeHandoffExpired {
		req.Reason = wire.CodeHandoffClosed
	}
	dir, err := k.mustDir(r)
	if err != nil {
		return nil, err
	}
	r.Reason = req.Reason
	if r.Phase == wire.CodeHandoffReceiving { // never opened: there is no work in it
		os.Remove(filepath.Join(dir, incomingName))
		if err := removeTree(filepath.Join(dir, treeName)); err != nil {
			return nil, err
		}
		r.Phase = wire.CodeHandoffSealed
		return k.state(r), k.save(r)
	}
	// Closed first: from here on every start and message is refused, also when a session does not end at once.
	if err := k.move(r, dir, "sealed", wire.CodeHandoffSealed); err != nil {
		return nil, err
	}
	for _, id := range r.Sessions {
		if err := k.deps.StopSession(ctx, id); err != nil {
			k.deps.Logf("code handoff %s: a session did not stop: %v", req.ID, err)
		}
	}
	tree := filepath.Join(dir, r.Tree)
	r.Unreturned = -1 // not known: it counts as changed
	if m, err := k.loadManifest(r); err == nil {
		if s, err := scanTree(ctx, tree); err == nil {
			r.Unreturned = len(changesOf(m, s)) + len(s.git) + len(s.odd)
		}
	}
	return k.state(r), errors.Join(k.save(r), shutFolders(tree))
}

// Purge deletes this node's folder for a handoff, not into a trash, and answers what it removed after looking again.
// On the receiving computer it wants a proof: that the source stored exactly this content, that nothing changed, or that the owner
// gave the changes up. Only a folder this package made and recorded is ever removed.
func (k *Keeper) Purge(ctx context.Context, req wire.CodeHandoffPurgeRequest) (*wire.CodeHandoffPurged, error) {
	side := k.sideOf(req.ID)
	release, err := k.lock(side, req.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(side, req.ID)
	if refusalCode(err) == wire.CodeHandoffUnknown {
		if _, statErr := os.Lstat(k.dir(side, req.ID)); errors.Is(statErr, fs.ErrNotExist) {
			return &wire.CodeHandoffPurged{Deleted: true, At: k.now().UTC()}, nil // nothing ever arrived here
		}
	}
	if err != nil {
		return nil, err
	}
	switch r.Phase {
	case wire.CodeHandoffPurgedNow:
		return r.Purged, nil
	case wire.CodeHandoffPurging:
		return k.finishPurge(r)
	}
	if side == sideWork {
		if err := k.provePurge(ctx, r, req); err != nil {
			return nil, err
		}
	}
	return k.finishPurge(r)
}

func (k *Keeper) provePurge(ctx context.Context, r *record, req wire.CodeHandoffPurgeRequest) error {
	dir, ok, err := k.ownDir(r)
	if err != nil || !ok {
		return err
	}
	if r.Tree == "" { // nothing was opened, so there is no work in it
		return nil
	}
	returned := req.Proof == wire.CodeHandoffPurgeReturned
	switch {
	case returned && (r.Phase != wire.CodeHandoffFrozen || r.Out == nil || req.ContentDigest == "" || req.ContentDigest != r.Out.ContentDigest):
		return refuse(wire.CodeHandoffMismatch, "the copy is not the one whose changes were stored, so it stays")
	case returned:
	case req.Proof != wire.CodeHandoffPurgeUnchanged && req.Proof != wire.CodeHandoffPurgeDiscard:
		return refuse(wire.CodeHandoffDenied, "a copy is deleted only with a reason")
	case r.Phase != wire.CodeHandoffSealed:
		return refuse(wire.CodeHandoffDenied, "a copy that is still open is closed before it is deleted")
	case req.Proof == wire.CodeHandoffPurgeDiscard:
		return nil
	}
	// Out of reach under a name nobody has seen, then looked at once more.
	if err := k.move(r, dir, "closing", r.Phase); err != nil {
		return err
	}
	tree := filepath.Join(dir, r.Tree)
	s, err := scanTree(ctx, tree)
	if err != nil {
		return err
	}
	if returned {
		if s.digest() != req.ContentDigest {
			return refuse(wire.CodeHandoffUnreturned, "the copy changed after its changes were packed, so it stays")
		}
		return nil
	}
	m, err := k.loadManifest(r)
	if err != nil {
		return err
	}
	if n := len(changesOf(m, s)) + len(s.git) + len(s.odd); n > 0 {
		r.Unreturned = n
		return errors.Join(refuse(wire.CodeHandoffUnreturned, "%d files in the copy were never taken back, so it stays", n), k.save(r), shutFolders(tree))
	}
	return nil
}

func (k *Keeper) resumePurge(side string, id wire.CodeHandoffID) (*wire.CodeHandoffPurged, error) {
	release, err := k.lock(side, id)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := k.load(side, id)
	if err != nil {
		return nil, err
	}
	if r.Phase != wire.CodeHandoffPurging {
		return r.Purged, nil
	}
	return k.finishPurge(r)
}

// finishPurge deletes a handoff whose deletion was allowed. The decision is recorded first, so a stop in the middle is
// finished later (Sweep, or the same call again) instead of leaving half a copy that looks alive.
func (k *Keeper) finishPurge(r *record) (*wire.CodeHandoffPurged, error) {
	dir, ok, err := k.ownDir(r)
	if err != nil {
		return nil, err
	}
	if r.Phase != wire.CodeHandoffPurging {
		r.Phase, r.Purged = wire.CodeHandoffPurging, &wire.CodeHandoffPurged{}
		if ok {
			r.Purged.Files, r.Purged.Bytes = measure(dir)
		}
		if err := k.save(r); err != nil {
			return nil, err
		}
	}
	if ok {
		if err := removeTree(dir); err != nil {
			return nil, err
		}
		syncDir(filepath.Dir(dir))
	}
	if err := os.Remove(k.manifestPath(r.Side, r.Grant.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("the folder is still there after it was deleted")
	}
	r.Phase, r.Purged.Deleted, r.Purged.At = wire.CodeHandoffPurgedNow, true, k.now().UTC()
	r.Tree, r.Out, r.Unreturned = "", nil, 0
	return r.Purged, k.save(r)
}

// measure counts what is about to be deleted.
func measure(dir string) (files int, bytes int64) {
	_ = openFolders(dir)
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files++
			if st, err := d.Info(); err == nil && st.Mode().IsRegular() {
				bytes += st.Size()
			}
		}
		return nil
	})
	return files, bytes
}

// removeTree deletes dir with everything in it, also folders without write permission. It follows no link.
func removeTree(dir string) error {
	if err := openFolders(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// openFolders gives the account back its access to every folder under dir, top down; a missing dir is fine.
func openFolders(dir string) error {
	st, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !st.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0o700 != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return eachFolder(dir, openFolders)
}

// shutFolders takes every access to the folders under dir away, bottom up.
func shutFolders(dir string) error {
	if err := eachFolder(dir, shutFolders); err != nil {
		return err
	}
	return os.Chmod(dir, 0)
}

func eachFolder(dir string, do func(string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			if err := do(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
