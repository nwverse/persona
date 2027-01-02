// Package spacedocstore persists manager-owned space documents, bounded revision
// history, and per-node sync watermarks in PostgreSQL over the domain-neutral
// db.Executor seam.
//
//persona:layer application
package spacedocstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"reflect"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// SpaceDoc is one version of a space document. Revision zero denotes absence.
// Exported as a type alias over an unexported struct so cross-package field
// access stays identical to the migrated internal/db shape while keeping
// app-exported-record at zero.
type SpaceDoc = spaceDoc

type spaceDoc struct {
	Slug, Content, Digest, Epoch, Source, Machine string
	Revision                                      int64
	Provisional                                   bool
}

var (
	ErrSpaceDocChanged     = errors.New("space document changed")
	ErrSpaceDocProvisional = errors.New("space document awaiting import")
)

// Store owns PostgreSQL persistence for assistant_space_docs,
// assistant_space_doc_history, and assistant_space_node_sync without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		return &Store{exec: *h}
	}
	return &Store{exec: exec}
}

// NewFromDB wraps database through db.NewExecutor so every statement and
// transaction uses the guarded pool, role bulkheads, and manager writer-lease
// fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding *db.DB,
// adapts it to a *Store. Returns nil when raw cannot provide a space document store.
func StoreOf(raw any) *Store {
	if raw == nil || isTypedNil(raw) {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		return New(v)
	}
	if p, ok := raw.(interface{ SpaceDocStoreHandle() *Store }); ok {
		return p.SpaceDocStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		return New(exec)
	}
	if embedded := embeddedDB(raw); embedded != nil {
		return NewFromDB(embedded)
	}
	return nil
}

// SpaceDocStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) SpaceDocStoreHandle() *Store { return s }

// Resolve returns raw as a T when raw already implements T (rejecting nil and
// typed-nil values), else adapts raw via StoreOf and asserts T on the resulting
// *Store. It preserves custom test fakes and wrappers while seamlessly adapting
// raw *db.DB / db.SQLHandle / embedded-*db.DB stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil || isTypedNil(raw) {
		return zero, false
	}
	if direct, ok := raw.(T); ok {
		return direct, true
	}
	if s := StoreOf(raw); s != nil {
		if v, ok := any(s).(T); ok {
			return v, true
		}
	}
	return zero, false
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

// embeddedDB extracts a non-nil embedded *db.DB from a struct (or pointer to struct)
// wrapper that embeds *db.DB without declaring its own SpaceDocStoreHandle / db.Executor.
func embeddedDB(raw any) *db.DB {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return nil
	}
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	rt := rv.Type()
	dbPtrType := reflect.TypeFor[*db.DB]()
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.Anonymous {
			continue
		}
		fv := rv.Field(i)
		if !fv.CanInterface() {
			continue
		}
		if f.Type == dbPtrType {
			if !fv.IsNil() {
				if d, ok := fv.Interface().(*db.DB); ok && d != nil {
					return d
				}
			}
			continue
		}
		if fv.Kind() == reflect.Struct || (fv.Kind() == reflect.Pointer && !fv.IsNil() && fv.Elem().Kind() == reflect.Struct) {
			if d := embeddedDB(fv.Interface()); d != nil {
				return d
			}
		}
	}
	return nil
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	if h, ok := s.exec.(*db.SQLHandle); ok {
		if h == nil {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	}
	return s.exec, nil
}

func spaceEpoch() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

const spaceColumns = `slug,content,digest,epoch,source_origin,imported_from_machine,revision,imported_at IS NULL`

func readDoc(row pgx.Row) (v SpaceDoc, err error) {
	err = row.Scan(&v.Slug, &v.Content, &v.Digest, &v.Epoch, &v.Source, &v.Machine, &v.Revision, &v.Provisional)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func (s *Store) SpaceDoc(ctx context.Context, slug string) (SpaceDoc, error) {
	exec, err := s.executor()
	if err != nil {
		return SpaceDoc{}, err
	}
	return readDoc(exec.QueryRow(ctx, `SELECT `+spaceColumns+` FROM assistant_space_docs WHERE slug=$1`, slug))
}

func (s *Store) InitSpaceDoc(ctx context.Context, v SpaceDoc) (SpaceDoc, error) {
	exec, err := s.executor()
	if err != nil {
		return SpaceDoc{}, err
	}
	err = exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO assistant_space_docs(slug,content,digest,epoch,source_origin,imported_from_machine,imported_at)
 VALUES($1,$2,$3,$4,$5,$6,CASE WHEN $7 THEN NULL ELSE now() END) ON CONFLICT(slug) DO NOTHING`, v.Slug, v.Content, v.Digest, spaceEpoch(), v.Source, v.Machine, v.Provisional)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 && v.Machine != "" {
			if err = syncDoc(ctx, tx, v.Slug, v.Machine, v.Digest); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return SpaceDoc{}, err
	}
	return s.SpaceDoc(ctx, v.Slug)
}

func archiveDoc(ctx context.Context, tx pgx.Tx, v SpaceDoc, actor string) error {
	_, err := tx.Exec(ctx, `INSERT INTO assistant_space_doc_history(slug,revision,content,digest,actor) VALUES($1,$2,$3,$4,$5)`, v.Slug, v.Revision, v.Content, v.Digest, actor)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM assistant_space_doc_history WHERE slug=$1 AND id IN
 (SELECT id FROM assistant_space_doc_history WHERE slug=$1 ORDER BY revision DESC,id DESC OFFSET 20)`, v.Slug)
	return err
}

// ChangeSpaceDoc checks the observed version under the same lock as history and the sync watermark.
// A late copy after adoption is archived without replacing the document.
func (s *Store) ChangeSpaceDoc(ctx context.Context, base, next SpaceDoc, actor, machine string) (SpaceDoc, error) {
	return s.changeSpaceDoc(ctx, base, next, actor, machine, nil)
}

// MergeSpaceDoc records the original node copy together with the merged watermark.
// A restart before delivery must not mistake the original state for a rollback edit.
func (s *Store) MergeSpaceDoc(ctx context.Context, base, next, original SpaceDoc) (SpaceDoc, error) {
	return s.changeSpaceDoc(ctx, base, next, "reconcile", next.Machine, &original)
}

func (s *Store) changeSpaceDoc(ctx context.Context, base, next SpaceDoc, actor, machine string, original *SpaceDoc) (SpaceDoc, error) {
	exec, err := s.executor()
	if err != nil {
		return SpaceDoc{}, err
	}
	var out SpaceDoc
	err = exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		v, err := readDoc(tx.QueryRow(ctx, `SELECT `+spaceColumns+` FROM assistant_space_docs WHERE slug=$1 FOR UPDATE`, base.Slug))
		if err != nil {
			out = v
			return err
		}
		out = v
		if actor == "human" && v.Provisional {
			return ErrSpaceDocProvisional
		}
		if v.Revision == 0 || base.Digest != v.Digest || base.Revision > 0 && base.Revision != v.Revision || base.Epoch != v.Epoch || base.Provisional != v.Provisional {
			return ErrSpaceDocChanged
		}
		switch actor {
		case "snapshot":
			next.Slug, next.Revision = v.Slug, v.Revision
			err = archiveDoc(ctx, tx, next, "reconcile")
		case "adopt":
			if !v.Provisional {
				return nil
			}
			_, err = tx.Exec(ctx, `UPDATE assistant_space_docs SET imported_at=now(),updated_at=now() WHERE slug=$1`, v.Slug)
			v.Provisional = false
			out = v
		case "state", "human", "reconcile":
			if next.Content == v.Content && next.Provisional == v.Provisional {
				return nil
			}
			if original != nil && original.Digest != next.Digest {
				original.Revision, original.Slug = v.Revision, v.Slug
				if err = archiveDoc(ctx, tx, *original, actor); err != nil {
					return err
				}
			}
			if err = archiveDoc(ctx, tx, v, actor); err != nil {
				return err
			}
			v, err = readDoc(tx.QueryRow(ctx, `UPDATE assistant_space_docs SET content=$2,digest=$3,revision=revision+1,source_origin=$4,
 imported_from_machine=$5,imported_at=CASE WHEN $6 THEN NULL ELSE coalesce(imported_at,now()) END,updated_at=now()
 WHERE slug=$1 RETURNING `+spaceColumns, v.Slug, next.Content, next.Digest, next.Source, next.Machine, next.Provisional))
			out = v
		default:
			return errors.New("unknown document change")
		}
		if err != nil {
			return err
		}
		if machine != "" {
			if err = syncDoc(ctx, tx, v.Slug, machine, v.Digest); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func syncDoc(ctx context.Context, tx pgx.Tx, slug, machine, digest string) error {
	_, err := tx.Exec(ctx, `INSERT INTO assistant_space_node_sync(slug,machine_id,digest) VALUES($1,$2,$3)
 ON CONFLICT(slug,machine_id) DO UPDATE SET digest=excluded.digest,synced_at=now()`, slug, machine, digest)
	return err
}

func (s *Store) MarkSpaceSynced(ctx context.Context, v SpaceDoc, machine string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	return exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT digest=$2 AND revision=$3 AND epoch=$4 FROM assistant_space_docs WHERE slug=$1 FOR UPDATE`, v.Slug, v.Digest, v.Revision, v.Epoch).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrSpaceDocChanged
		}
		return syncDoc(ctx, tx, v.Slug, machine, v.Digest)
	})
}

func (s *Store) SpaceNodeSync(ctx context.Context, slug, machine string) (string, error) {
	exec, err := s.executor()
	if err != nil {
		return "", err
	}
	var digest string
	err = exec.QueryRow(ctx, `SELECT digest FROM assistant_space_node_sync WHERE slug=$1 AND machine_id=$2`, slug, machine).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return digest, err
}

func (s *Store) SpaceDocHistory(ctx context.Context, slug string) ([]SpaceDoc, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT content,digest,revision FROM assistant_space_doc_history WHERE slug=$1 ORDER BY revision DESC,id DESC`, slug)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v SpaceDoc, err error) {
		err = row.Scan(&v.Content, &v.Digest, &v.Revision)
		return
	})
}

func (s *Store) ProvisionalSpaces(ctx context.Context) ([]string, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT slug FROM assistant_space_docs WHERE imported_at IS NULL ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) RotateSpaceEpoch(ctx context.Context, slug, epoch string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	tag, err := exec.Exec(ctx, `UPDATE assistant_space_docs SET epoch=$3 WHERE slug=$1 AND epoch=$2`, slug, epoch, spaceEpoch())
	if err == nil && tag.RowsAffected() == 0 {
		return ErrSpaceDocChanged
	}
	return err
}
