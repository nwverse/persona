package supervisionstore

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	a "github.com/nwverse/persona/server/internal/assistant/supervisors/supervisorsadapt"
)

// Cache belongs to one service. Published maps are immutable. Serializing
// misses with invalidation keeps an older read from overtaking a commit.
type Cache struct {
	mu    sync.Mutex
	last  *snapshot
	until time.Time
	err   error
}
type snapshot struct {
	byID, bySpace map[string]a.Record
	all           []a.Record
}

func (c *Cache) Invalidate() {
	c.mu.Lock()
	c.until = time.Time{}
	c.mu.Unlock()
}

func (d Directory) Shared(c *Cache, leaders []string, tracks func(func(string, string, string)), changed func(context.Context, []string, []string)) Directory {
	d.cache = c
	d.leaders, d.tracks, d.changed = leaders, tracks, changed
	return d
}

func (s *snapshot) add(v a.Record) {
	if v.ID == "" {
		return
	}
	if _, ok := s.byID[v.ID]; ok {
		return
	}
	if v.IsSpace() {
		s.bySpace[v.Space] = v
	}
	s.byID[v.ID] = v
	s.all = append(s.all, v)
}

func (d Directory) load(ctx context.Context, s *snapshot) error {
	if d.repo == nil {
		for _, id := range d.leaders {
			if id != d.main && id != d.background {
				s.add(a.Record{ID: id, Scope: "direction"})
			}
		}
		if d.tracks != nil {
			d.tracks(func(slug, id, name string) {
				if slug != "" && id != d.main && id != d.background {
					s.add(a.Record{ID: id, Space: slug, Scope: "space", Name: name})
				}
			})
		}
		return nil
	}
	return d.repo.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.conversation_id,s.scope,s.space_slug,
 CASE WHEN s.scope='space' THEN coalesce(nullif(t.title,''),s.space_slug) ELSE s.name END,
 s.machine_id,s.outside_json,s.projects_json,s.notes,s.created_at
 FROM assistant_supervisors s LEFT JOIN assistant_tracks t ON t.slug=s.space_slug
 WHERE s.ended_at IS NULL AND (s.scope='direction' OR (t.slug IS NOT NULL AND t.archived_at IS NULL))
 ORDER BY s.scope,s.sort_order,s.space_slug,s.seat_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v a.Record
			if err := rows.Scan(&v.ID, &v.Scope, &v.Space, &v.Name, &v.MachineID, &v.Outside, &v.Projects, &v.Notes, &v.CreatedAt); err != nil {
				return err
			}
			s.add(v)
		}
		return rows.Err()
	})
}

func (d Directory) read(ctx context.Context) (*snapshot, error) {
	c := d.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.until) {
		return c.last, c.err
	}
	fresh := &snapshot{byID: make(map[string]a.Record), bySpace: make(map[string]a.Record)}
	if err := d.load(ctx, fresh); err != nil {
		log.Printf("refresh active supervisors: %v", err)
		if c.last == nil || c.err != nil {
			memory := d
			memory.repo = nil
			_ = memory.load(ctx, fresh)
			c.last, c.err = fresh, err
		}
		c.until = time.Now().Add(200 * time.Millisecond)
	} else {
		c.last, c.err, c.until = fresh, nil, time.Now().Add(2*time.Second)
	}
	return c.last, c.err
}

func clone(v a.Record) a.Record {
	v.Projects = slices.Clone(v.Projects)
	v.Outside = slices.Clone(v.Outside)
	if v.CreatedAt != nil {
		at := *v.CreatedAt
		v.CreatedAt = &at
	}
	return v
}

func (d Directory) ActiveSupervisor(ctx context.Context, id string) (a.Record, bool) {
	s, _ := d.read(ctx)
	v, ok := s.byID[id]
	return clone(v), ok
}
func (d Directory) SpaceSupervisorOf(ctx context.Context, slug string) (a.Record, bool) {
	s, _ := d.read(ctx)
	v, ok := s.bySpace[slug]
	return clone(v), ok
}
func (d Directory) ActiveSupervisors(ctx context.Context) ([]a.Record, error) {
	s, err := d.read(ctx)
	out := make([]a.Record, 0, len(s.all))
	for _, v := range s.all {
		out = append(out, clone(v))
	}
	return out, err
}
func (d Directory) Spaces(ctx context.Context) ([]a.Record, error) {
	all, err := d.ActiveSupervisors(ctx)
	return slices.DeleteFunc(all, func(v a.Record) bool { return !v.IsSpace() }), err
}

// SpaceLeads pins the assignment snapshot for a whole custody walk.
func (d Directory) SpaceLeads(ctx context.Context) func(string) string {
	snap, _ := d.read(ctx)
	return func(slug string) string { return snap.bySpace[slug].ID }
}
