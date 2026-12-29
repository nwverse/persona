package cloudkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/wire"
)

// How long the journal's entries matter.
const (
	// UnsettledHold is how long a create whose outcome is unknown keeps other creates out of its account: by then a
	// vendor's list is taken to show what it made.
	UnsettledHold = 10 * time.Minute
	// attemptKept is how long an attempt is remembered: after it the same request id may create anew.
	attemptKept = 24 * time.Hour
)

// The states of an attempt that is not over.
const (
	// attemptUnsettled: the create was sent, or was about to be, and its outcome is unknown. The same request only
	// looks for what it made.
	attemptUnsettled = "unsettled"
	// attemptRejected: the vendor made something that was not what was asked for and it could not be removed again.
	attemptRejected = "rejected"
)

// attempt is one create that did not end in a known way.
type attempt struct {
	Account  wire.CloudAccountID  `json:"account"`
	State    string               `json:"state"`
	Instance wire.CloudInstanceID `json:"instance,omitempty"` // what a rejected attempt left
	At       time.Time            `json:"at"`
}

// journal remembers the creates whose outcome is not known, by their marker: in memory, and in a file of the
// extension's own data directory when there is one, so that a restart of the program does not forget them. An entry is
// written before the vendor is asked and dropped once the outcome is known, so a program that died in between finds
// the attempt unsettled. The file holds markers, account names and times: nothing of a credential.
type journal struct {
	mu      sync.Mutex
	path    string // "" keeps it in memory only
	loaded  bool
	broken  error // why the file could not be used; set once, when it was read
	entries map[string]attempt
}

// load reads the file once. Only a file that is not there is an empty journal: one that cannot be read, or does not
// hold a journal, is an error, and the journal then answers that error to everything, so that nothing is created on
// the strength of attempts it could not see.
func (j *journal) load(now time.Time) error {
	if j.loaded {
		return j.broken
	}
	j.loaded, j.entries = true, map[string]attempt{}
	if j.path == "" {
		return nil
	}
	raw, err := os.ReadFile(j.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		j.broken = fmt.Errorf("the record of earlier creates (%s) could not be read", filepath.Base(j.path))
		return j.broken
	}
	var read map[string]attempt
	if err := json.Unmarshal(raw, &read); err != nil || read == nil {
		j.broken = fmt.Errorf("the record of earlier creates (%s) is damaged", filepath.Base(j.path))
		return j.broken
	}
	for marker, a := range read {
		if now.Sub(a.At) <= attemptKept {
			j.entries[marker] = a
		}
	}
	return nil
}

// save writes the entries; a journal without a file has nothing to write.
func (j *journal) save() error {
	if j.path == "" {
		return nil
	}
	raw, err := json.Marshal(j.entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
		return err
	}
	return pluginkit.WriteFileAtomic(j.path, raw, 0o600)
}

// get is the attempt of marker that is not over, if any.
func (j *journal) get(marker string, now time.Time) (attempt, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.load(now); err != nil {
		return attempt{}, false, err
	}
	a, ok := j.entries[marker]
	return a, ok, nil
}

// put records the attempt of marker; an error means it could not be kept, and the create must not go on.
func (j *journal) put(marker string, a attempt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.load(a.At); err != nil {
		return err
	}
	old, had := j.entries[marker]
	j.entries[marker] = a
	if err := j.save(); err != nil {
		if had {
			j.entries[marker] = old
		} else {
			delete(j.entries, marker)
		}
		return err
	}
	return nil
}

// drop forgets the attempt of marker: its outcome is known. A file that cannot be written keeps the entry, which
// errs towards not creating.
func (j *journal) drop(marker string, now time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.load(now) != nil {
		return
	}
	if old, ok := j.entries[marker]; ok {
		delete(j.entries, marker)
		if j.save() != nil {
			j.entries[marker] = old
		}
	}
}

// holds reports an unsettled attempt of another request in account that is younger than UnsettledHold, and how long
// it still holds the account.
func (j *journal) holds(account wire.CloudAccountID, marker string, now time.Time) (time.Duration, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.load(now); err != nil {
		return 0, false, err
	}
	var left time.Duration
	for m, a := range j.entries {
		if m != marker && a.Account == account && a.State == attemptUnsettled {
			if d := UnsettledHold - now.Sub(a.At); d > left {
				left = d
			}
		}
	}
	return left, left > 0, nil
}

// accountLocks serializes the creates of one account: from reading what exists to the end of the create, so two
// requests cannot both find nothing and both create.
type accountLocks struct {
	mu    sync.Mutex
	locks map[wire.CloudAccountID]chan struct{}
}

// lock waits for account's turn, or for ctx to end; unlock gives the turn back.
func (l *accountLocks) lock(ctx context.Context, account wire.CloudAccountID) (unlock func(), err error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[wire.CloudAccountID]chan struct{}{}
	}
	turn, ok := l.locks[account]
	if !ok {
		turn = make(chan struct{}, 1)
		l.locks[account] = turn
	}
	l.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
