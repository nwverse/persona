package supervisorsadapt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	s "github.com/nwverse/persona/server/internal/assistant/supervisors"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
)

type repository interface {
	Transaction(context.Context, func(pgx.Tx) error) error
	ConversationRegistrations(context.Context, string) ([]db.SpaceConversation, error)
	Tracks(context.Context) ([]db.Track, error)
}

type Directory struct {
	repo             repository
	main, background string
	restricted       func(context.Context, string) bool
}

func Open(store any, main, background string, restricted func(context.Context, string) bool) Directory {
	repo, _ := store.(repository)
	return Directory{repo, main, background, restricted}
}

type View struct {
	ID        string          `json:"id"`
	Scope     string          `json:"scope"`
	Space     string          `json:"space_slug,omitempty"`
	Name      string          `json:"name,omitempty"`
	MachineID string          `json:"machine_id,omitempty"`
	Outside   json.RawMessage `json:"outside,omitempty"`
	Projects  json.RawMessage `json:"projects,omitempty"`
	Notes     string          `json:"notes,omitempty"`
	CreatedAt time.Time       `json:"at"`
}

func (d Directory) lookup(ctx context.Context, where, arg string) (View, bool) {
	var v View
	if d.repo == nil || arg == "" {
		return v, false
	}
	err := d.repo.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT conversation_id,scope,space_slug,name,machine_id,outside_json,projects_json,notes,created_at
 FROM assistant_supervisors WHERE ended_at IS NULL AND `+where, arg).Scan(&v.ID, &v.Scope, &v.Space, &v.Name, &v.MachineID, &v.Outside, &v.Projects, &v.Notes, &v.CreatedAt)
	})
	return v, err == nil
}
func (d Directory) ActiveSupervisor(ctx context.Context, id string) (View, bool) {
	return d.lookup(ctx, "conversation_id=$1", id)
}
func (d Directory) SpaceSupervisorOf(ctx context.Context, slug string) (View, bool) {
	return d.lookup(ctx, "scope='space' AND space_slug=$1", slug)
}
func (d Directory) Spaces(ctx context.Context) ([]View, error) {
	out := []View{}
	if d.repo == nil {
		return out, nil
	}
	err := d.repo.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT conversation_id,scope,space_slug,name,created_at FROM assistant_supervisors
 WHERE scope='space' AND ended_at IS NULL ORDER BY space_slug`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v View
			if err := rows.Scan(&v.ID, &v.Scope, &v.Space, &v.Name, &v.CreatedAt); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func conversation(raw string) s.ConversationID {
	id, _ := outcome.Unpack(s.ParseConversationID(raw))
	return id
}
func (d Directory) role(id string, v View) s.Role {
	var active opt.Option[s.Seat]
	if seat, f := outcome.Unpack(Restore(Record{ID: v.ID, Scope: v.Scope})); f == nil {
		active = opt.Some(seat)
	}
	return s.RoleOf(conversation(id), conversation(d.main), conversation(d.background), active)
}
func (d Directory) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	v, _ := d.ActiveSupervisor(ctx, id)
	switch d.role(id, v) {
	case s.RoleMain():
		return supervisionrole.RoleMain()
	case s.RoleLeader():
		return supervisionrole.RoleLeader()
	case s.RoleBackground():
		return supervisionrole.RoleBackground()
	default:
		return supervisionrole.RoleSide()
	}
}

type path []string

func (p *path) VisitConversationID(id s.ConversationID) { *p = append(*p, id.Wire()) }
func (d Directory) SupervisionChainAbove(ctx context.Context, id, slug string) []string {
	v, _ := d.ActiveSupervisor(ctx, id)
	lead, _ := d.SpaceSupervisorOf(ctx, slug)
	var p path
	s.EscalationChain(d.role(id, v), conversation(id), conversation(lead.ID), conversation(d.main)).Accept(&p)
	return p
}

type Target struct {
	Space, Origin, Supervisor string
	PrivacyBlocked            bool
}

func (d Directory) CanGovern(ctx context.Context, id string, t Target) bool {
	if t.PrivacyBlocked {
		return false
	}
	v, _ := d.ActiveSupervisor(ctx, id)
	home, f := outcome.Unpack(s.ParseSpace(v.Space))
	space, g := outcome.Unpack(s.ParseSpace(t.Space))
	return f == nil && g == nil && d.role(id, v).CanGovern(conversation(id), home, s.NewTarget(space, conversation(t.Origin), conversation(t.Supervisor)))
}

var ErrAssignment = i18n.Err("assistant-supervisors.invalid")

func (d Directory) validate(ctx context.Context, slug, id string) error {
	if id == "" {
		return nil
	}
	if strings.TrimSpace(id) != id || d.restricted == nil || d.restricted(ctx, id) {
		return ErrAssignment
	}
	rows, err := d.repo.ConversationRegistrations(ctx, id)
	if err != nil {
		return err
	}
	seat, f := outcome.Unpack(Restore(Record{ID: id, Scope: "space"}))
	requested, g := outcome.Unpack(s.ParseSpace(slug))
	if f != nil || g != nil {
		return ErrAssignment
	}
	found := false
	for _, r := range rows {
		if r.SessionID != id {
			continue
		}
		home, h := outcome.Unpack(s.ParseSpace(r.Space))
		if r.Deleted || r.Archived || h != nil || !s.ValidateAssign(seat, d.role(id, View{}), home, requested).IsOk() {
			return ErrAssignment
		}
		found = true
	}
	if !found {
		return ErrAssignment
	}
	return nil
}

// SetSpaceSupervisor applies an optional legacy track edit in the same transaction.
// The row lock serializes replacements and the unique index arbitrates competing spaces.
func (d Directory) SetSpaceSupervisor(ctx context.Context, slug, id string, edit *db.Track) error {
	return d.change(ctx, slug, id, edit, false)
}
func (d Directory) change(ctx context.Context, slug, id string, edit *db.Track, migrate bool) error {
	if d.repo == nil {
		return i18n.Err("http-status.unavailable")
	}
	invalid := d.validate(ctx, slug, id)
	if invalid != nil && (!migrate || !errors.Is(invalid, ErrAssignment)) {
		return invalid
	}
	err := d.repo.Transaction(ctx, func(tx pgx.Tx) error {
		var archived bool
		var current string
		var rev int64
		err := tx.QueryRow(ctx, `SELECT archived_at IS NOT NULL,revision FROM assistant_tracks WHERE slug=$1 FOR UPDATE`, slug).Scan(&archived, &rev)
		if errors.Is(err, pgx.ErrNoRows) {
			return db.ErrTrackNotFound
		}
		if err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT conversation_id FROM assistant_supervisors WHERE scope='space' AND space_slug=$1 AND ended_at IS NULL),'')`, slug).Scan(&current); err != nil {
			return err
		}
		if edit != nil && rev != edit.Revision {
			return db.ErrTrackRevision
		}
		if archived || (edit != nil && edit.ArchivedAt != nil) {
			invalid = ErrAssignment
		}
		if !migrate && invalid != nil {
			return invalid
		}
		if migrate {
			if current != "" && current != id {
				invalid = ErrAssignment
			}
			if _, err = tx.Exec(ctx, `UPDATE assistant_tracks SET config_override=config_override-'supervisor',revision=revision+1 WHERE slug=$1`, slug); err != nil {
				return err
			}
		} else if edit != nil {
			if _, err = db.UpdateTrackTx(ctx, tx, *edit, rev); err != nil {
				return err
			}
		}
		if invalid != nil || current == id {
			return nil
		}
		if current != "" {
			if _, err = tx.Exec(ctx, `UPDATE assistant_supervisors SET ended_at=now(),updated_at=now() WHERE space_slug=$1 AND ended_at IS NULL`, slug); err != nil {
				return err
			}
		}
		if id == "" {
			return nil
		}
		tag, err := tx.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope,space_slug) VALUES($1,'space',$2) ON CONFLICT DO NOTHING`, id, slug)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if migrate {
				invalid = ErrAssignment
				return nil
			}
			return ErrAssignment
		}
		return nil
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrAssignment
	}
	if err != nil {
		return err
	}
	return invalid
}
