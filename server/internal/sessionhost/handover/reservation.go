package handover

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// A failed rename of gen-N must not discard an already detached reader.
// Keep a sealed v2 copy next to the generations. Only the immediate successor
// is eligible, and a later successful publication supersedes this copy.
const spareFile = "pending.json"
const installingFile = "installing"

func (st Store) spare(s sessionhost.Snapshot) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(st.dir, spareFile), data)
}

// Interrupted is evidence of an unfinished installation even if the
// committed pointer cannot be read. A current pointer alone is insufficient.
func (st Store) Interrupted() (sessionhost.Snapshot, error) {
	gen, err := st.readGen(installingFile)
	if err != nil {
		return sessionhost.Snapshot{}, err
	}
	if gen == 0 {
		return sessionhost.Snapshot{}, ErrNoSnapshot
	}
	return st.Read(gen)
}

// Reserved includes the short interval after Commit and before the resident
// has installed its readers. Plain committed snapshots are never replayed.
func (st Store) Reserved(committed uint64) (sessionhost.Snapshot, error) {
	if data, e := os.ReadFile(filepath.Join(st.dir, spareFile)); e == nil {
		if s, e := Decode(data); e == nil && s.Generation == committed+1 {
			return st.publishReserved(s)
		}
	}
	s, err := st.RecoverPending(committed)
	if s.Generation != 0 || committed == 0 || !errors.Is(err, ErrNoSnapshot) {
		return s, err
	}
	if installing, e := st.readGen(installingFile); e == nil && installing == committed {
		if last, e := st.Read(committed); e == nil {
			last.Generation++
			return st.publishReserved(last)
		}
	}
	return s, err
}

// MergeRecords adds only independently verified live records missing from
// the reserved generation. Prefer a matching record only when its
// applied cursor has advanced, or it proves the sealed identity obsolete.
func (st Store) MergeRecords(s sessionhost.Snapshot, records, companions []sessionhost.Hosted) (sessionhost.Snapshot, error) {
	changed := false
	merge := func(entries, extra []sessionhost.Hosted) []sessionhost.Hosted {
		for _, e := range extra {
			i := slices.IndexFunc(entries, func(h sessionhost.Hosted) bool { return h.Conv == e.Conv })
			if i < 0 {
				entries = append(entries, e)
				changed = true
				continue
			}
			h := entries[i]
			if e.OutSeq > h.OutSeq || h.HostPID != e.HostPID || h.HostStart != e.HostStart || h.ChildPID != e.ChildPID || h.ChildStart != e.ChildStart {
				entries[i] = e
				changed = true
			}
		}
		return entries
	}
	s.Entries = merge(s.Entries, records)
	s.Companions = merge(s.Companions, companions)
	if !changed {
		return s, nil
	}
	return st.publishReserved(s)
}

func (st Store) publishReserved(s sessionhost.Snapshot) (sessionhost.Snapshot, error) {
	s = Seal(s)
	if err := Validate(s); err != nil {
		return sessionhost.Snapshot{}, err
	}
	if _, err := st.Write(s); err != nil {
		return s, fmt.Errorf("%w: %w", ErrPublish, err)
	}
	return s, nil
}

func (st Store) beginInstall(s sessionhost.Snapshot) error {
	if len(s.Entries)+len(s.Companions) == 0 {
		return nil
	}
	if err := writeAtomic(filepath.Join(st.dir, installingFile), genText(s.Generation)); err != nil {
		return fmt.Errorf("%w: mark installation: %w", ErrCommit, err)
	}
	return nil
}

// Installed closes the crash window only after the adapters have run.
func (st Store) Installed() {
	if os.Remove(filepath.Join(st.dir, installingFile)) == nil {
		syncDir(st.dir)
	}
}

// Repair finishes only the disk transaction. The resident recording loop
// owns it and joins before the next exit. No stream is attached twice.
type Repair struct {
	store Store
	snap  sessionhost.Snapshot
}

func NewRepair(store Store, snap sessionhost.Snapshot) *Repair { return &Repair{store, snap} }

func (r *Repair) Finish() bool {
	committed, err := r.store.Committed()
	if err != nil {
		return false
	}
	if committed >= r.snap.Generation {
		if committed == r.snap.Generation {
			r.store.Installed()
		}
		return true
	}
	if committed+1 != r.snap.Generation {
		return false
	}
	if _, err := r.store.Write(r.snap); err != nil {
		return false
	}
	if err := r.store.Commit(r.snap.Generation); err != nil {
		return false
	}
	r.store.Installed()
	return true
}
