// Package memorypurge coordinates durable deletion across the manager's
// archive and memory installations.
//
//persona:layer application
package memorypurge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SettingKey is the manager's durable purge and tombstone ledger. One atomic
// row update assigns the epoch and records all required cleanup obligations.
const SettingKey = "memory.purge_ledger.v1"

var (
	ErrRevoked     = errors.New("memory policy revision revoked")
	ErrConflict    = errors.New("purge request conflicts with its durable intent")
	ErrUnavailable = errors.New("memory purge ledger unavailable")
	ErrReadback    = errors.New("memory purge readback incomplete")
)

type Store interface {
	Setting(context.Context, string, any) (bool, error)
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// Engine is an internal manager port. A legacy notification is never a
// receipt. Only an adapter with a durable operation and fresh readback may
// implement this port.
type Engine interface {
	Purge(context.Context, assistantwire.PurgeTombstone, assistantwire.PurgeTarget) (assistantwire.PurgeReceipt, error)
	Readback(context.Context, assistantwire.PurgeTombstone, assistantwire.PurgeTarget) (assistantwire.PurgeReadback, error)
}

// All commit and fence transitions in a manager process share this guard.
// Slow fetch/model work takes a revision without holding the lock.
var policyMu sync.RWMutex
var revision atomic.Uint64

func StoreOf(raw any) Store {
	st, _ := raw.(Store)
	return st
}

// Revision invalidates in-process caches whenever a new fence or a verified
// receipt becomes visible.
func Revision() uint64 { return revision.Load() }

func Load(ctx context.Context, st Store) (assistantwire.PurgeLedger, error) {
	var ledger assistantwire.PurgeLedger
	if st == nil {
		return ledger, ErrUnavailable
	}
	_, err := st.Setting(ctx, SettingKey, &ledger)
	return ledger, err
}

func update(ctx context.Context, st Store, edit func(*assistantwire.PurgeLedger) (bool, error)) (assistantwire.PurgeLedger, error) {
	var ledger assistantwire.PurgeLedger
	if st == nil {
		return ledger, ErrUnavailable
	}
	policyMu.Lock()
	defer policyMu.Unlock()
	var changed bool
	raw, err := st.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		var current assistantwire.PurgeLedger
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &current); err != nil {
				return nil, err
			}
		}
		if current.Intents == nil {
			current.Intents = make(map[assistantwire.PurgeID]assistantwire.PurgeIntent)
		}
		var err error
		changed, err = edit(&current)
		if err != nil || !changed {
			return nil, err
		}
		return json.Marshal(current)
	})
	if err != nil {
		// A lost commit response may have committed the fence.
		revision.Add(1)
		return ledger, err
	}
	if changed {
		revision.Add(1)
	}
	if len(raw) != 0 {
		err = json.Unmarshal(raw, &ledger)
	}
	return ledger, err
}

func normalize(selector assistantwire.PurgeSelector) assistantwire.PurgeSelector {
	selector.ArchiveSources = slices.Clone(selector.ArchiveSources)
	slices.Sort(selector.ArchiveSources)
	selector.ArchiveSources = slices.Compact(selector.ArchiveSources)
	return selector
}

func sameSelector(a, b assistantwire.PurgeSelector) bool {
	return a.Source == b.Source && a.IncludeInbox == b.IncludeInbox && slices.Equal(a.ArchiveSources, b.ArchiveSources) &&
		reflect.DeepEqual(a.Artifact, b.Artifact)
}

func newID() assistantwire.PurgeID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return assistantwire.PurgeID(hex.EncodeToString(b[:]))
}

func validID(id assistantwire.PurgeID) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	return !strings.ContainsAny(string(id), " \t\r\n")
}

// Register remembers all potentially exposed datasets, including disabled
// installations. A later installation with unknown lineage must clear the
// existing tombstones before its data can participate in recall.
func Register(ctx context.Context, st Store, targets []assistantwire.PurgeTarget) error {
	if len(targets) == 0 {
		return nil
	}
	l, err := Load(ctx, st)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(targets, func(target assistantwire.PurgeTarget) bool {
		return !slices.Contains(l.Installations, target)
	}) {
		return nil
	}
	_, err = update(ctx, st, func(l *assistantwire.PurgeLedger) (bool, error) {
		return register(l, targets), nil
	})
	return err
}

func register(l *assistantwire.PurgeLedger, targets []assistantwire.PurgeTarget) bool {
	changed := false
	for _, target := range targets {
		if target.Installation == "" || target.Dataset == "" || slices.Contains(l.Installations, target) {
			continue
		}
		l.Installations = append(l.Installations, target)
		changed = true
		for id, intent := range l.Intents {
			intent.Receipts = append(intent.Receipts, pendingReceipt(intent.Tombstone, target))
			if LocalSettled(intent) {
				advance(&intent)
			}
			l.Intents[id] = intent
		}
	}
	return changed
}

func pendingReceipt(t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) assistantwire.PurgeReceipt {
	return assistantwire.PurgeReceipt{Target: target, ID: t.ID, Epoch: t.Epoch, Pending: 1}
}

// Accept atomically establishes the tombstone and the access fence. A legacy
// request with no ID resumes a matching unfinished local cleanup.
func Accept(ctx context.Context, st Store, id assistantwire.PurgeID, selector assistantwire.PurgeSelector, targets []assistantwire.PurgeTarget) (assistantwire.PurgeIntent, error) {
	selector = normalize(selector)
	if (selector.Source == "") == (selector.Artifact == nil) || (id != "" && !validID(id)) {
		return assistantwire.PurgeIntent{}, ErrConflict
	}
	requestID := id
	if requestID == "" {
		requestID = newID()
	}
	ledger, err := update(ctx, st, func(l *assistantwire.PurgeLedger) (bool, error) {
		if id != "" {
			if old, ok := l.Intents[id]; ok {
				if !sameSelector(old.Tombstone.Selector, selector) {
					return false, ErrConflict
				}
				return register(l, targets), nil
			}
		} else {
			for key, old := range l.Intents {
				if !LocalSettled(old) && sameSelector(old.Tombstone.Selector, selector) {
					requestID = key
					return register(l, targets), nil
				}
			}
		}
		register(l, targets)
		l.Epoch++
		t := assistantwire.PurgeTombstone{ID: requestID, Selector: selector, Epoch: l.Epoch}
		intent := assistantwire.PurgeIntent{Tombstone: t, Phase: assistantwire.PurgeAccepted, InboxDone: !selector.IncludeInbox}
		for _, target := range l.Installations {
			intent.Receipts = append(intent.Receipts, pendingReceipt(t, target))
		}
		// Accepted and fenced are deliberately in the same durable update:
		// there is no committed window in which a deletion can still recall.
		intent.Phase = assistantwire.PurgeFenced
		l.Intents[requestID] = intent
		return true, nil
	})
	return ledger.Intents[requestID], err
}

func LocalSettled(i assistantwire.PurgeIntent) bool {
	if i.Tombstone.Selector.Artifact != nil {
		return i.ArtifactDone
	}
	return i.ArchiveDone && i.InboxDone
}

func Pending(i assistantwire.PurgeIntent) bool {
	if !LocalSettled(i) {
		return true
	}
	return slices.ContainsFunc(i.Receipts, func(r assistantwire.PurgeReceipt) bool { return !r.Verified })
}

func advance(i *assistantwire.PurgeIntent) {
	if !LocalSettled(*i) {
		i.Phase = assistantwire.PurgeFenced
		return
	}
	if Pending(*i) {
		if i.Phase != assistantwire.PurgeEnginePending {
			i.Phase = assistantwire.PurgeLocalDone
		}
	} else {
		i.Phase = assistantwire.PurgeComplete
	}
}

func editIntent(ctx context.Context, st Store, id assistantwire.PurgeID, epoch assistantwire.PolicyEpoch, edit func(*assistantwire.PurgeIntent) bool) (assistantwire.PurgeIntent, error) {
	ledger, err := update(ctx, st, func(l *assistantwire.PurgeLedger) (bool, error) {
		i, ok := l.Intents[id]
		if !ok || i.Tombstone.Epoch != epoch {
			return false, ErrConflict
		}
		if !edit(&i) {
			return false, nil
		}
		l.Intents[id] = i
		return true, nil
	})
	return ledger.Intents[id], err
}

func ArchiveDone(ctx context.Context, st Store, t assistantwire.PurgeTombstone, counts assistantwire.KBForgotten) (assistantwire.PurgeIntent, error) {
	return editIntent(ctx, st, t.ID, t.Epoch, func(i *assistantwire.PurgeIntent) bool {
		if i.ArchiveDone {
			return false
		}
		i.ArchiveDone, i.Archive = true, counts
		advance(i)
		return true
	})
}

func ArtifactDone(ctx context.Context, st Store, t assistantwire.PurgeTombstone) (assistantwire.PurgeIntent, error) {
	return editIntent(ctx, st, t.ID, t.Epoch, func(i *assistantwire.PurgeIntent) bool {
		if i.ArtifactDone {
			return false
		}
		i.ArtifactDone = true
		advance(i)
		return true
	})
}

func InboxDone(ctx context.Context, st Store, t assistantwire.PurgeTombstone, count int) (assistantwire.PurgeIntent, error) {
	return editIntent(ctx, st, t.ID, t.Epoch, func(i *assistantwire.PurgeIntent) bool {
		if i.InboxDone {
			return false
		}
		i.InboxDone, i.Inbox = true, count
		advance(i)
		return true
	})
}

// Failed records a retryable local failure without discarding successful
// steps or the fence. Provider outages remain pending.
func Failed(ctx context.Context, st Store, t assistantwire.PurgeTombstone) error {
	_, err := editIntent(ctx, st, t.ID, t.Epoch, func(i *assistantwire.PurgeIntent) bool {
		if LocalSettled(*i) || i.Phase == assistantwire.PurgeFailed {
			return false
		}
		i.Phase = assistantwire.PurgeFailed
		return true
	})
	return err
}

// ArchiveBlocked closes the legacy KB read surface while its raw or mixed
// derived files have yet to be removed. The local worker opens it separately.
func ArchiveBlocked(l assistantwire.PurgeLedger) bool {
	for _, i := range l.Intents {
		if i.Tombstone.Selector.Artifact == nil && !i.ArchiveDone {
			return true
		}
	}
	return false
}

func InboxBlocked(l assistantwire.PurgeLedger) bool {
	for _, i := range l.Intents {
		if i.Tombstone.Selector.IncludeInbox && !i.InboxDone {
			return true
		}
	}
	return false
}

// ArtifactRevoked prevents autonomous recreation and historical rollback
// of a memory file the owner explicitly forgot.
func ArtifactRevoked(l assistantwire.PurgeLedger, id assistantwire.ProvenanceArtifactID) bool {
	for _, i := range l.Intents {
		if a := i.Tombstone.Selector.Artifact; a != nil && a.ID == id {
			return true
		}
	}
	return false
}

func ArtifactPending(l assistantwire.PurgeLedger, id assistantwire.ProvenanceArtifactID) bool {
	for _, i := range l.Intents {
		if a := i.Tombstone.Selector.Artifact; a != nil && a.ID == id && !i.ArtifactDone {
			return true
		}
	}
	return false
}

func SourceBlocked(l assistantwire.PurgeLedger, source string, inbox bool) bool {
	for _, i := range l.Intents {
		if i.Tombstone.Selector.Source == source && ((!inbox && !i.ArchiveDone) || (inbox && !i.InboxDone)) {
			return true
		}
	}
	return false
}

func TargetBlocked(l assistantwire.PurgeLedger, target assistantwire.PurgeTarget) bool {
	for _, i := range l.Intents {
		for _, r := range i.Receipts {
			if r.Target == target && !r.Verified {
				return true
			}
		}
	}
	return false
}

// Check rejects an obsolete read/retain/reflect generation. Commit holds the
// policy read lock through the actual side effect, closing the check/write race.
func Check(ctx context.Context, st Store, epoch assistantwire.PolicyEpoch) error {
	l, err := Load(ctx, st)
	if err != nil {
		return err
	}
	if l.Epoch != epoch {
		return ErrRevoked
	}
	return nil
}

func Commit(ctx context.Context, st Store, epoch assistantwire.PolicyEpoch, write func() error) error {
	policyMu.RLock()
	defer policyMu.RUnlock()
	if err := Check(ctx, st, epoch); err != nil {
		return err
	}
	return write()
}

type epochKey struct{}
type epochFence struct {
	store Store
	epoch assistantwire.PolicyEpoch
}

// WithEpoch carries the policy observed before a background operation reads
// its inputs, through the model call and the writeback.
func WithEpoch(ctx context.Context, st Store, epoch assistantwire.PolicyEpoch) context.Context {
	return context.WithValue(ctx, epochKey{}, epochFence{st, epoch})
}

// CaptureWork snapshots the policy before reading inputs. Nested operations
// keep the original generation.
func CaptureWork(ctx context.Context, raw any) (context.Context, error) {
	if _, ok := ctx.Value(epochKey{}).(epochFence); ok {
		return ctx, CheckWork(ctx)
	}
	st := StoreOf(raw)
	if st == nil {
		return ctx, ctx.Err()
	}
	l, err := Load(ctx, st)
	if err != nil {
		return ctx, err
	}
	return WithEpoch(ctx, st, l.Epoch), nil
}

func WorkEpoch(ctx context.Context) assistantwire.PolicyEpoch {
	fence, _ := ctx.Value(epochKey{}).(epochFence)
	return fence.epoch
}

func CheckWork(ctx context.Context) error {
	if fence, ok := ctx.Value(epochKey{}).(epochFence); ok {
		return Check(ctx, fence.store, fence.epoch)
	}
	return ctx.Err()
}

func CommitWork(ctx context.Context, write func() error) error {
	if fence, ok := ctx.Value(epochKey{}).(epochFence); ok {
		return Commit(ctx, fence.store, fence.epoch, write)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return write()
}

// ResumeEngines retries only obligations without a verified receipt. A nil
// resolver result represents an unavailable, disabled or legacy installation.
func ResumeEngines(ctx context.Context, st Store, intent assistantwire.PurgeIntent, resolve func(assistantwire.PurgeTarget) Engine) (assistantwire.PurgeIntent, error) {
	if !LocalSettled(intent) {
		return intent, nil
	}
	t := intent.Tombstone
	if intent.Phase == assistantwire.PurgeLocalDone {
		var err error
		intent, err = editIntent(ctx, st, t.ID, t.Epoch, func(i *assistantwire.PurgeIntent) bool {
			if i.Phase != assistantwire.PurgeLocalDone {
				return false
			}
			i.Phase = assistantwire.PurgeEnginePending
			return true
		})
		if err != nil {
			return intent, err
		}
	}
	for _, old := range intent.Receipts {
		if old.Verified {
			continue
		}
		engine := resolve(old.Target)
		if engine == nil {
			continue
		}
		receipt, err := engine.Purge(ctx, t, old.Target)
		if err != nil || !validReceipt(t, old.Target, receipt) {
			continue
		}
		// Persist reported progress even if readback is not yet possible.
		// The provider cannot mark its own receipt verified.
		receipt.Verified = false
		receipt.Checkpoint = 0
		receipt.CompletedAt = time.Time{}
		if receipt.Pending == 0 {
			readback, readErr := engine.Readback(ctx, t, old.Target)
			if readErr == nil && readback.Target == old.Target && readback.ID == t.ID && readback.Epoch == t.Epoch &&
				readback.Checkpoint >= t.Epoch && readback.Remaining == 0 && resolve(old.Target) != nil {
				receipt.Verified = true
				receipt.Checkpoint = readback.Checkpoint
				receipt.CompletedAt = time.Now().UTC()
			}
		}
		intent, err = editIntent(ctx, st, t.ID, t.Epoch, func(i *assistantwire.PurgeIntent) bool {
			for n, current := range i.Receipts {
				if current.Target == receipt.Target && !current.Verified && current != receipt {
					i.Receipts[n] = receipt
					advance(i)
					return true
				}
			}
			return false
		})
		if err != nil {
			return intent, err
		}
	}
	return intent, nil
}

func validReceipt(t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget, r assistantwire.PurgeReceipt) bool {
	return r.Target == target && r.ID == t.ID && r.Epoch == t.Epoch && r.Pending >= 0 &&
		r.Matched >= 0 && r.Removed >= 0 && r.Removed <= r.Matched && r.Recomputed >= 0 &&
		r.Recomputed <= r.Matched-r.Removed && r.Pending == r.Matched-r.Removed-r.Recomputed &&
		r.Operation != "" && len(r.Operation) <= 128
}

// MergeRestore keeps newer tombstones when installing an older snapshot.
// Receipts belonging to state that was rolled back must be earned again.
// A tombstone already settled in the backup is not replayed against later
// data from that same backup.
func MergeRestore(saved, current assistantwire.PurgeLedger) (assistantwire.PurgeLedger, error) {
	if saved.Intents == nil {
		saved.Intents = make(map[assistantwire.PurgeID]assistantwire.PurgeIntent)
	}
	saved.Epoch = max(saved.Epoch, current.Epoch)
	register(&saved, current.Installations)
	for id, live := range current.Intents {
		if old, ok := saved.Intents[id]; ok {
			if !sameSelector(old.Tombstone.Selector, live.Tombstone.Selector) || old.Tombstone.Epoch != live.Tombstone.Epoch {
				return assistantwire.PurgeLedger{}, ErrConflict
			}
			continue
		}
		t := live.Tombstone
		i := assistantwire.PurgeIntent{Tombstone: t, Phase: assistantwire.PurgeFenced, InboxDone: !t.Selector.IncludeInbox}
		for _, target := range saved.Installations {
			i.Receipts = append(i.Receipts, pendingReceipt(t, target))
		}
		saved.Intents[id] = i
	}
	if len(saved.Intents) != 0 {
		saved.Epoch++ // pre-restore operation generations cannot commit.
	}
	return saved, nil
}

// SameLedger compares restored metadata after round-tripping through
// Postgres. The setting contains no content payloads.
func SameLedger(a, b assistantwire.PurgeLedger) bool { return reflect.DeepEqual(a, b) }
