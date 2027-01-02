// Package spacestore owns the hub copy of each space document and its ordered delivery.
//
//persona:layer application
package spacestore

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/spacestore/spacedocstore"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Repository is implemented by the manager's repository store and its embedded space document store.
type Repository interface {
	SpaceDoc(context.Context, string) (spacedocstore.SpaceDoc, error)
	InitSpaceDoc(context.Context, spacedocstore.SpaceDoc) (spacedocstore.SpaceDoc, error)
	ChangeSpaceDoc(context.Context, spacedocstore.SpaceDoc, spacedocstore.SpaceDoc, string, string) (spacedocstore.SpaceDoc, error)
	MergeSpaceDoc(context.Context, spacedocstore.SpaceDoc, spacedocstore.SpaceDoc, spacedocstore.SpaceDoc) (spacedocstore.SpaceDoc, error)
	SpaceDocHistory(context.Context, string) ([]spacedocstore.SpaceDoc, error)
	SpaceNodeSync(context.Context, string, string) (string, error)
	MarkSpaceSynced(context.Context, spacedocstore.SpaceDoc, string) error
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

type settingRepository interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

type compositeRepository struct {
	*spacedocstore.Store
	settingRepository
}

// ResolveRepository returns raw as a Repository when it already implements Repository
// (rejecting nil and typed-nil values), else combines spacedocstore.StoreOf(raw) with
// raw's settings methods so raw *db.DB, embedded-*db.DB wrappers, and db.Executor
// composites work alongside repositorystore.Store and test stubs.
func ResolveRepository(raw any) (Repository, bool) {
	if raw == nil || isTypedNil(raw) {
		return nil, false
	}
	if direct, ok := raw.(Repository); ok {
		return direct, true
	}
	settings, ok := raw.(settingRepository)
	if !ok {
		return nil, false
	}
	docs := spacedocstore.StoreOf(raw)
	if docs == nil {
		return nil, false
	}
	return compositeRepository{Store: docs, settingRepository: settings}, true
}

func isTypedNil(raw any) bool {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return true
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

// Fleet supplies live trust decisions. An offline member can block import but never receive a call.
type Fleet interface {
	Directory(context.Context, string) string
	Template(context.Context, string) string
	Machines(context.Context, string) (primary string, devices []w.Device, trusted []string, sensitive bool, err error)
	Controlled(context.Context, string) bool
	Original(context.Context, string) bool
	Announced(string) bool
	Call(context.Context, string, w.SpaceMDCall) (w.SpaceMD, error)
	Prepare(context.Context, string, string) error
}

type target struct {
	id                         string
	candidate, primary, online bool
}

const activeWindow = 14 * 24 * time.Hour
const windowKey = "space_document.candidate_window_started_at"
const seenKey = "space_document.last_capable."

// Remember records the last hello even when a downgrade removes the capability.
func (s *Store) Remember(ctx context.Context, id string) {
	if !s.fleet.Controlled(ctx, id) {
		return
	}
	var seen time.Time
	if s.fleet.Announced(id) {
		seen = time.Now().UTC()
	}
	if err := s.db.PutSetting(ctx, seenKey+id, seen); err != nil {
		s.log("space document: record hello machine_id=%s: %v", id, err)
		return
	}
	s.seen.Store(id, seen)
}

// RefreshSeen keeps a long-lived connection eligible after it disconnects.
// Only the first observation each hour needs a durable update.
func (s *Store) RefreshSeen(ctx context.Context, devices []w.Device) {
	for _, d := range devices {
		if !d.Online || !s.fleet.Announced(d.ID) {
			continue
		}
		if at, ok := s.seen.Load(d.ID); ok && time.Since(at.(time.Time)) < time.Hour {
			continue
		}
		s.Remember(ctx, d.ID)
	}
}

func (s *Store) targets(ctx context.Context, slug string) ([]target, error) {
	primary, devices, trusted, sensitive, err := s.fleet.Machines(ctx, slug)
	if err != nil {
		return nil, err
	}
	ids := append([]string{primary}, trusted...)
	for _, d := range devices {
		ids = append(ids, d.ID)
	}
	var out []target
	for i, id := range ids {
		if id == "" || slices.Contains(ids[:i], id) || !s.fleet.Controlled(ctx, id) {
			continue
		}
		candidate := slices.Contains(trusted, id)
		if sensitive && !candidate {
			continue
		}
		i := slices.IndexFunc(devices, func(d w.Device) bool { return d.ID == id })
		// Online can include the reconnect grace period. A live connection without
		// the capability supersedes the previous hello, a lost connection does not.
		online := i >= 0 && devices[i].Online && s.fleet.Announced(id)
		if !online {
			if !candidate {
				continue
			}
			// A missing hello on upgrade is unknown. The global grace period only
			// retires incidental session hosts. Never infer an original file's absence
			// from the age of its computer alone.
			if id == primary || s.fleet.Original(ctx, id) {
				watermark, err := s.db.SpaceNodeSync(ctx, slug, id)
				if err != nil {
					return nil, err
				}
				if watermark != "" {
					continue
				}
			} else {
				if i >= 0 && devices[i].Reachable {
					continue
				}
				var seen time.Time
				found, err := s.db.Setting(ctx, seenKey+id, &seen)
				if err != nil {
					return nil, err
				}
				if !found {
					seen = s.windowStart
				}
				if !seen.IsZero() && time.Since(seen) >= activeWindow || found && seen.IsZero() {
					continue
				}
			}
		}
		out = append(out, target{id, candidate, id == primary, online})
	}
	return out, nil
}

func (s *Store) spaceSyncMachineAllowed(ctx context.Context, id, slug string, provisional bool) bool {
	targets, err := s.targets(ctx, slug)
	return err == nil && slices.ContainsFunc(targets, func(m target) bool {
		return m.id == id && spacework.SyncTargetAllowed(provisional, m.candidate, m.online, true)
	})
}

func (s *Store) get(ctx context.Context, id, slug string) (w.SpaceMD, error) {
	return s.call(ctx, id, spacedocstore.SpaceDoc{Slug: slug}, w.SpaceMDCall{Op: w.SpaceMDGet})
}

// Recheck trust and version immediately before each mutation, including the second half of a write.
func (s *Store) call(ctx context.Context, id string, v spacedocstore.SpaceDoc, c w.SpaceMDCall) (w.SpaceMD, error) {
	dir := s.fleet.Directory(ctx, v.Slug)
	if dir == "" || !s.spaceSyncMachineAllowed(ctx, id, v.Slug, v.Provisional) {
		return w.SpaceMD{}, errUnavailable
	}
	if c.Op != w.SpaceMDGet {
		if err := s.current(ctx, v); err != nil {
			return w.SpaceMD{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.Dir, c.Slug = dir, v.Slug
	return s.fleet.Call(ctx, id, c)
}

func New(ctx context.Context, d Repository, f Fleet, log func(string, ...any)) *Store {
	s := &Store{ctx: ctx, db: d, fleet: f, log: log}
	// UpdateSetting locks the key across overlapping manager starts. Returning
	// nil preserves the first timestamp even after restarts and rolling upgrades.
	raw, err := d.UpdateSetting(ctx, windowKey, func(current json.RawMessage) (json.RawMessage, error) {
		if len(current) > 0 {
			return nil, nil
		}
		return json.Marshal(time.Now().UTC())
	})
	if err != nil || json.Unmarshal(raw, &s.windowStart) != nil {
		log("space document: cannot load candidate window, retaining unknown computers")
	}
	return s
}
