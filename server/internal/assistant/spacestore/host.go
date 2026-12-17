// Package spacestore owns the hub copy of each space document and its ordered delivery.
//
//persona:layer application
package spacestore

import (
	"context"
	"slices"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Fleet supplies live trust decisions. An offline member can block import but never receive a call.
type Fleet interface {
	Space(context.Context, string) (dir, initial string)
	Machines(context.Context, string) (primary string, devices []w.Device, trusted []string, sensitive bool)
	Controlled(context.Context, string) bool
	Announced(string) bool
	Call(context.Context, string, w.SpaceMDCall) (w.SpaceMD, error)
	Prepare(context.Context, string, string) error
}

type target struct {
	id                         string
	candidate, primary, online bool
}

const activeWindow = 14 * 24 * time.Hour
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
	}
}

func (s *Store) targets(ctx context.Context, slug string) ([]target, error) {
	primary, devices, trusted, sensitive := s.fleet.Machines(ctx, slug)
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
		online := slices.ContainsFunc(devices, func(d w.Device) bool { return d.ID == id && d.Online })
		if online {
			if !s.fleet.Announced(id) {
				continue
			}
		} else {
			if !candidate {
				continue
			}
			var seen time.Time
			if _, err := s.db.Setting(ctx, seenKey+id, &seen); err != nil {
				return nil, err
			}
			if time.Since(seen) > activeWindow {
				continue
			}
		}
		out = append(out, target{id, candidate, id == primary, online})
	}
	return out, nil
}

func (s *Store) spaceSyncMachineAllowed(ctx context.Context, id, slug string) bool {
	targets, err := s.targets(ctx, slug)
	return err == nil && slices.ContainsFunc(targets, func(m target) bool { return m.id == id && m.online })
}

func (s *Store) call(ctx context.Context, id, slug string, c w.SpaceMDCall) (w.SpaceMD, error) {
	dir, _ := s.fleet.Space(ctx, slug)
	if dir == "" || !s.spaceSyncMachineAllowed(ctx, id, slug) {
		return w.SpaceMD{}, errUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.Dir, c.Slug = dir, slug
	return s.fleet.Call(ctx, id, c)
}

func New(ctx context.Context, d *db.DB, f Fleet, log func(string, ...any)) *Store {
	return &Store{ctx: ctx, db: d, fleet: f, log: log}
}
