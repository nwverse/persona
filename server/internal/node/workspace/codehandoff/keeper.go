// Package codehandoff is the node's side of a code handoff (docs/server/code-handoff.md): one commit's files from
// named folders go to one other computer, its changes come back onto a branch of their own, and the copy is deleted.
// The computer with the repository packs and applies (source.go, apply.go); the other opens, collects, seals and
// purges (work.go, purge.go) and holds its sessions to the grant (admit.go).
//
// Each node keeps its own record of a handoff and checks every call against it, so a wrong or repeated call from the
// manager cannot widen a grant, write outside the folders or delete a folder this package did not make. Everything
// lives under <data>/code-handoffs: records/ holds the records and manifests, source/<id>/ the packages on the
// source, and work/<id>/ the copy and packages on the receiving computer.
//
//persona:layer application
package codehandoff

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
	"time"

	"github.com/nwverse/persona/server/internal/link"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DirName is the folder in the node's data folder.
const DirName = "code-handoffs"

const (
	recordsDir = "records"
	sideSource = "source"
	sideWork   = "work"

	treeName     = "tree"   // the copy while it is worked on
	incomingName = "in.pkg" // a package being received
	outgoingName = "out.pkg"

	tombstoneAge = 30 * 24 * time.Hour
	startingFor  = 6 * time.Minute // how long a start that may have made a session holds the place of the one a grant allows
)

// Deps is what the package asks of the node.
type Deps interface {
	// MayRead is the node's read guard for a path whose links are already followed.
	MayRead(path string) error
	// Expand is path as the node reads it: "~/" is the home.
	Expand(path string) string
	// StopSession ends a session that runs in a copy; onlyIdle leaves one that is in the middle of a turn.
	StopSession(ctx context.Context, session string, onlyIdle bool) error
	// SessionFolder is the folder a session was started in, "" when it is not known.
	SessionFolder(session string) string
	// Live are the running sessions with their folders.
	Live() map[string]string
	// RunsIn is the folder a running session's own program is in: its terminal may have been opened in another.
	RunsIn(session string) string
	// Terminal reports whether a start goes to a terminal Agent, whose mode and environment this node sets itself.
	Terminal(ctx context.Context, kind, launcher, agentType string) bool
	// CurrentID is the id a session goes by now, when the given one is an earlier id of it.
	CurrentID(session string) string
	Logf(format string, args ...any)
}

// Keeper runs the handoffs of one data folder.
type Keeper struct {
	base string
	deps Deps
	now  func() time.Time
}

// New keeps handoffs under dataDir.
func New(dataDir string, deps Deps) *Keeper {
	return &Keeper{base: filepath.Join(dataDir, DirName), deps: deps, now: time.Now}
}

// record is what this node knows of one handoff. It outlives the content as a tombstone without the manifest.
type record struct {
	Side           string                `json:"side"`
	Grant          wire.CodeHandoffGrant `json:"grant"`
	Phase          wire.CodeHandoffPhase `json:"phase"`
	DirID          string                `json:"dir_id"`
	ManifestDigest string                `json:"manifest_digest,omitempty"`
	UpdatedAt      time.Time             `json:"updated_at"`

	// The package being received.
	InSize   int64  `json:"in_size,omitempty"`
	InSHA256 string `json:"in_sha256,omitempty"`
	// The package this node prepared: the source's files, or the copy's changes.
	Out *wire.CodeHandoffPackage `json:"out,omitempty"`

	Root          string                   `json:"root,omitempty"`    // source: the repository's folder
	Omitted       []string                 `json:"omitted,omitempty"` // source: what was left out
	Applied       *wire.CodeHandoffApplied `json:"applied,omitempty"`
	AppliedSHA256 string                   `json:"applied_sha256,omitempty"` // the package Applied came from

	Tree       string                `json:"tree,omitempty"` // work: the copy's folder in work/<id>
	FrozenFrom wire.CodeHandoffPhase `json:"frozen_from,omitempty"`
	Reason     string                `json:"reason,omitempty"` // why it was sealed
	Unreturned int                   `json:"unreturned,omitempty"`
	Sessions   []string              `json:"sessions,omitempty"`
	StartingAt time.Time             `json:"starting_at,omitzero"`
	ToStop     []string              `json:"to_stop,omitempty"` // sessions that must end and have not been seen to

	Purged *wire.CodeHandoffPurged `json:"purged,omitempty"`
}

func refuse(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// refusalCode is err's code, "" when it has none.
func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func (k *Keeper) recordPath(side string, id wire.CodeHandoffID) string {
	return filepath.Join(k.base, recordsDir, side+"-"+string(id)+".json")
}

func (k *Keeper) manifestPath(side string, id wire.CodeHandoffID) string {
	return filepath.Join(k.base, recordsDir, side+"-"+string(id)+".manifest")
}

func (k *Keeper) dir(side string, id wire.CodeHandoffID) string {
	return filepath.Join(k.base, side, string(id))
}

// lock holds one handoff for one step; a second step at the same time is told to come back.
func (k *Keeper) lock(side string, id wire.CodeHandoffID) (func(), error) {
	return k.lockFile(side, id, false)
}

func (k *Keeper) lockWait(side string, id wire.CodeHandoffID) (func(), error) {
	return k.lockFile(side, id, true)
}

func (k *Keeper) lockFile(side string, id wire.CodeHandoffID, wait bool) (func(), error) {
	if !id.Valid() {
		return nil, refuse(wire.CodeHandoffUnknown, "invalid handoff id")
	}
	if err := k.prepareBase(); err != nil {
		return nil, err
	}
	release, err := link.LockFile(filepath.Join(k.base, recordsDir, side+"-"+string(id)+".lock"), wait)
	if errors.Is(err, link.ErrLocked) {
		return nil, refuse(wire.CodeHandoffBusy, "another step of this handoff is running; try again in a moment")
	}
	return release, err
}

// prepareBase makes the package's own folders, private to the account, and refuses links in their place.
func (k *Keeper) prepareBase() error {
	for _, dir := range []string{k.base, filepath.Join(k.base, recordsDir), filepath.Join(k.base, sideSource), filepath.Join(k.base, sideWork)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		st, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a folder", dir)
		}
	}
	return nil
}

func (k *Keeper) load(side string, id wire.CodeHandoffID) (*record, error) {
	raw, err := os.ReadFile(k.recordPath(side, id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, refuse(wire.CodeHandoffUnknown, "this computer has no handoff %s", id)
	}
	if err != nil {
		return nil, err
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("handoff record %s: %w", id, err)
	}
	if r.Side != side || r.Grant.ID != id {
		return nil, refuse(wire.CodeHandoffMismatch, "the record of handoff %s names another one", id)
	}
	return &r, nil
}

func (k *Keeper) save(r *record) error {
	r.UpdatedAt = k.now().UTC()
	return writeJSON(k.recordPath(r.Side, r.Grant.ID), r)
}

func (k *Keeper) loadManifest(r *record) (*wire.CodeHandoffManifest, error) {
	raw, err := os.ReadFile(k.manifestPath(r.Side, r.Grant.ID))
	if err != nil {
		return nil, err
	}
	var m wire.CodeHandoffManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m.Digest() != r.ManifestDigest {
		return nil, refuse(wire.CodeHandoffMismatch, "the stored list of files no longer matches its hash")
	}
	return &m, nil
}

// writeJSON replaces path durably: a crash leaves the old file or the new one.
func writeJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// syncDir makes a rename in dir durable where the system can (Windows has no such call for a folder).
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// makeDir makes this handoff's folder. The record is written before it, so a stop never leaves a folder nobody knows.
func (k *Keeper) makeDir(r *record) (err error) {
	if _, there, err := k.ownDir(r); err != nil || there {
		return err
	}
	r.DirID = ""
	if err := k.save(r); err != nil {
		return err
	}
	dir := k.dir(r.Side, r.Grant.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if r.DirID, err = localws.FileID(dir); err != nil {
		return err
	}
	return k.save(r)
}

// ownDir is this handoff's folder, checked to be the very one that was made for it. It is absent with ok false.
func (k *Keeper) ownDir(r *record) (dir string, ok bool, err error) {
	dir = k.dir(r.Side, r.Grant.ID)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return dir, false, nil
	}
	if r.DirID == "" { // a stop came between making it and recording it: only an empty folder can be that one
		if err := os.Remove(dir); err != nil {
			return "", false, refuse(wire.CodeHandoffMismatch, "the folder of handoff %s is not the one Persona made", r.Grant.ID)
		}
		return dir, false, nil
	}
	got, err := localws.FileID(dir)
	if err != nil {
		return "", false, err
	}
	if got != r.DirID {
		return "", false, refuse(wire.CodeHandoffMismatch, "the folder of handoff %s is not the one Persona made", r.Grant.ID)
	}
	return dir, true, nil
}

func (k *Keeper) mustDir(r *record) (string, error) {
	dir, ok, err := k.ownDir(r)
	if err == nil && !ok {
		err = refuse(wire.CodeHandoffUnknown, "the folder of handoff %s is gone", r.Grant.ID)
	}
	return dir, err
}

func (k *Keeper) checkGrant(g wire.CodeHandoffGrant) error {
	now := k.now()
	switch {
	case !g.ID.Valid():
		return refuse(wire.CodeHandoffUnknown, "invalid handoff id")
	case g.TodoID == "" || g.SourceID == "" || g.TargetID == "" || g.SourceID == g.TargetID:
		return refuse(wire.CodeHandoffMismatch, "a handoff names one task and two different computers")
	case !g.Access.Valid():
		return refuse(wire.CodeHandoffDenied, "unknown access %q", g.Access)
	case g.MaxBytes <= 0 || g.MaxBytes > wire.CodeHandoffMaxBytes:
		return refuse(wire.CodeHandoffTooLarge, "the size limit must be between 1 byte and %d MB", wire.CodeHandoffMaxBytes>>20)
	case !g.ExpiresAt.After(now):
		return refuse(wire.CodeHandoffExpired, "the handoff has expired")
	case g.ExpiresAt.After(now.Add(wire.CodeHandoffMaxLife + time.Hour)): // an hour for clocks that differ
		return refuse(wire.CodeHandoffDenied, "a handoff lasts at most %d days", int(wire.CodeHandoffMaxLife.Hours())/24)
	}
	return nil
}

func sameGrant(a, b wire.CodeHandoffGrant) bool {
	if !a.ExpiresAt.Equal(b.ExpiresAt) {
		return false
	}
	a.ExpiresAt, b.ExpiresAt = time.Time{}, time.Time{}
	return a == b
}

// records are this side's handoffs; one that does not read is logged and left alone.
func (k *Keeper) records(side string) []*record {
	entries, err := os.ReadDir(filepath.Join(k.base, recordsDir))
	if err != nil {
		return nil
	}
	var out []*record
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), side+"-")
		if id, ok2 := strings.CutSuffix(id, ".json"); ok && ok2 {
			r, err := k.load(side, wire.CodeHandoffID(id))
			if err != nil {
				k.deps.Logf("code handoff: %v", err)
				continue
			}
			out = append(out, r)
		}
	}
	return out
}

// Sweep finishes what a stop interrupted and closes what expired, also while no manager is connected.
func (k *Keeper) Sweep(ctx context.Context) {
	for _, side := range []string{sideWork, sideSource} {
		for _, r := range k.records(side) {
			if err := k.sweepOne(ctx, r); err != nil && refusalCode(err) != wire.CodeHandoffBusy {
				k.deps.Logf("code handoff %s: %v", r.Grant.ID, err)
			}
		}
	}
}

// underWay are the phases in which a copy still has an end to come to.
var underWay = []wire.CodeHandoffPhase{wire.CodeHandoffActive, wire.CodeHandoffFrozen}

// Watch closes copies when their time is over and finishes what was left, until ctx ends. A copy whose time ran out
// while another was closed is next at once; one that could not be closed waits for the minute.
func (k *Keeper) Watch(ctx context.Context) {
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	for looked := k.now(); ; {
		select {
		case <-ctx.Done():
			return
		case <-k.nextEnd(looked):
		case <-minute.C:
		}
		looked = k.now()
		k.Sweep(ctx)
	}
}

// nextEnd ticks when the first copy that ends after since is over, nil when there is none.
func (k *Keeper) nextEnd(since time.Time) <-chan time.Time {
	var next time.Time
	for _, r := range k.records(sideWork) {
		if end := r.Grant.ExpiresAt; slices.Contains(underWay, r.Phase) && r.Reason == "" && end.After(since) && (next.IsZero() || end.Before(next)) {
			next = end
		}
	}
	if next.IsZero() {
		return nil
	}
	return time.After(next.Sub(k.now()))
}

func (k *Keeper) sweepOne(ctx context.Context, r *record) error {
	id, now := r.Grant.ID, k.now()
	if len(r.ToStop) > 0 || len(k.strays(r)) > 0 {
		if err := k.stopLeft(ctx, id); err != nil {
			return err
		}
	}
	switch {
	case r.Side == sideSource && r.Phase == wire.CodeHandoffReceiving && now.Sub(r.UpdatedAt) > time.Hour:
		release, err := k.lock(sideSource, id)
		if err != nil {
			return err
		}
		defer release()
		if again, err := k.load(sideSource, id); err != nil || again.Phase != wire.CodeHandoffReceiving {
			return nil // finished meanwhile
		}
		return k.dropUnfinished(r)
	case r.Phase == wire.CodeHandoffPurging:
		_, err := k.resumePurge(r.Side, id)
		return err
	case r.Phase == wire.CodeHandoffPurgedNow:
		if now.Sub(r.UpdatedAt) < tombstoneAge || now.Before(r.Grant.ExpiresAt) {
			return nil
		}
		for _, p := range []string{k.recordPath(r.Side, id), filepath.Join(k.base, recordsDir, r.Side+"-"+string(id)+".lock")} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	case r.Side == sideWork && r.Phase == wire.CodeHandoffActive && now.Before(r.Grant.ExpiresAt),
		r.Phase == wire.CodeHandoffFrozen && r.Out == nil && now.Before(r.Grant.ExpiresAt) && now.Sub(r.UpdatedAt) > time.Hour:
		return k.restore(r)
	case r.Side == sideWork && !now.Before(r.Grant.ExpiresAt) && slices.Contains([]wire.CodeHandoffPhase{wire.CodeHandoffReceiving, wire.CodeHandoffActive, wire.CodeHandoffFrozen}, r.Phase):
		_, err := k.Shut(ctx, wire.CodeHandoffSealRequest{ID: id, Reason: wire.CodeHandoffExpired})
		return err
	}
	return nil
}

// restore brings a copy back to its place when a stop came while it was being closed.
func (k *Keeper) restore(r *record) error {
	if _, err := os.Lstat(filepath.Join(k.dir(sideWork, r.Grant.ID), treeName)); err == nil {
		return nil
	}
	release, err := k.lock(sideWork, r.Grant.ID)
	if err != nil {
		return err
	}
	defer release()
	again, err := k.load(sideWork, r.Grant.ID)
	if err != nil || again.Phase != r.Phase || again.Out != nil {
		return err // another step went on with it meanwhile
	}
	dir, err := k.mustDir(again)
	if err != nil {
		return err
	}
	return k.thaw(again, dir)
}
