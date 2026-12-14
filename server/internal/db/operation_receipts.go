package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

var (
	ErrPayloadMismatch = errors.New("payload_mismatch: Payload Mismatch")
	ErrVersionConflict = errors.New("version_conflict: expected_version does not match")
	ErrOperationReplay = errors.New("operation already recorded")
)

type Operation struct {
	scope, key, digest, kind string
	hash                     [sha256.Size]byte
	expected                 *int64
	receipt                  json.RawMessage
}

func NewOperation(scope, kind, key, digest string, expected *int64, payload any) (*Operation, error) {
	if scope == "" || strings.TrimSpace(key) == "" || len(key) > 256 || len(digest) > 256 ||
		strings.ContainsRune(key+digest, 0) {
		return nil, errors.New("invalid operation key or digest")
	}
	raw, err := json.Marshal([]any{kind, expected, payload})
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(raw)
	if digest == "" {
		digest = hex.EncodeToString(hash[:])
	}
	return &Operation{scope: scope, key: key, digest: digest, kind: kind, hash: hash, expected: expected}, nil
}

func (op *Operation) Receipt() json.RawMessage { return op.receipt }

func (op *Operation) CheckVersion(version int64) error {
	if op != nil && op.expected != nil && *op.expected != version {
		return ErrVersionConflict
	}
	return nil
}

type OperationReader interface {
	ReadOperation(context.Context, *Operation) error
}

func (d *DB) ReadOperation(ctx context.Context, op *Operation) error {
	return op.read(ctx, d.pool)
}

func (op *Operation) read(ctx context.Context, query interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	op.receipt = nil
	var hash []byte
	var digest, kind string
	var receipt json.RawMessage
	err := query.QueryRow(ctx, `SELECT request_hash, payload_sha, entity_kind,
		json_build_object('origin_op_id', origin_op_id, 'payload_sha', payload_sha,
			'entity_kind', entity_kind, 'result_ref', result_ref,
			'result_version', result_version, 'terminal_status', terminal_status)
		FROM operation_receipts WHERE tenant_scope = $1 AND origin_op_id = $2`, op.scope, op.key).
		Scan(&hash, &digest, &kind, &receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if op.kind != "" && (kind != op.kind || digest != op.digest || !bytes.Equal(hash, op.hash[:])) {
		return ErrPayloadMismatch
	}
	op.receipt = receipt
	return nil
}

func (op *Operation) apply(ctx context.Context, tx pgx.Tx, write func() (string, int64, error)) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, op.scope, op.key); err != nil {
		return err
	}
	if err := op.read(ctx, tx); err != nil {
		return err
	}
	if op.receipt != nil {
		return ErrOperationReplay
	}
	ref, version, err := write()
	if err != nil {
		return err
	}
	status := "committed"
	if op.kind == "page_action" {
		status = "pending"
	}
	_, err = tx.Exec(ctx, `INSERT INTO operation_receipts
		(tenant_scope, origin_op_id, payload_sha, request_hash, entity_kind, result_ref, result_version, terminal_status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, op.scope, op.key, op.digest, op.hash[:], op.kind, ref, version, status)
	if err != nil {
		return err
	}
	return op.read(ctx, tx)
}

func (op *Operation) CreateTodo(ctx context.Context, tx pgx.Tx, create func() (string, error)) error {
	return op.apply(ctx, tx, func() (string, int64, error) {
		if err := op.CheckVersion(0); err != nil {
			return "", 0, err
		}
		id, err := create()
		if err != nil {
			return "", 0, err
		}
		var updated int64
		err = tx.QueryRow(ctx, `SELECT (extract(epoch FROM updated_at)*1000000)::bigint FROM todos WHERE id=$1`, id).Scan(&updated)
		return id, updated, err
	})
}
