package topology

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func RunCreate(ctx context.Context, manager string, store any, args json.RawMessage, create func(*db.Operation) (string, error)) (string, error) {
	var key struct {
		ID string `json:"origin_op_id"`
	}
	if err := json.Unmarshal(args, &key); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	if key.ID == "" {
		return create(nil)
	}
	reader, ok := store.(db.OperationReader)
	if !ok {
		return "", errors.New("operation receipts require a persistent store")
	}
	op, err := createOperation(manager, key.ID, args)
	if err != nil {
		return "", err
	}
	if err := reader.ReadOperation(ctx, op); err != nil {
		return "", err
	}
	if op.Receipt() != nil {
		return string(op.Receipt()), nil
	}
	result, err := create(op)
	if errors.Is(err, db.ErrOperationReplay) || err == nil && op.Receipt() != nil {
		return string(op.Receipt()), nil
	}
	return result, err
}

func createOperation(manager, key string, args json.RawMessage) (*db.Operation, error) {
	var fields struct {
		Digest   string `json:"payload_sha"`
		Expected *int64 `json:"expected_version"`
		Topic    string `json:"topic_message_id"`
	}
	if err := json.Unmarshal(args, &fields); err != nil {
		return nil, err
	}
	if fields.Topic != "" {
		return nil, errors.New("topic_message_id does not support operation receipts")
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	for _, name := range []string{"origin_op_id", "payload_sha", "expected_version", "tenant_scope"} {
		delete(payload, name)
	}
	return db.NewOperation(cmp.Or(manager, assistantwire.AssistantID), "todo", key, fields.Digest, fields.Expected, payload)
}

func CheckCreateRetry(ctx context.Context, list func(context.Context, string) ([]db.TodoBlockerRow, error), existing, requested db.TodoRow, bindings *repository.CreateBindings, blockers []string) error {
	if requested.PartOf != "" && requested.PartOf != existing.PartOf {
		return fmt.Errorf("to-do %s already exists with a different part_of", existing.ID)
	}
	if bindings != nil {
		return fmt.Errorf("to-do %s already exists; associations were not changed: read todo_repositories_get and edit with todo_repositories_set", existing.ID)
	}
	conflict := fmt.Errorf("to-do %s already exists with different prerequisites or PR blockers", existing.ID)
	for _, dep := range requested.After {
		if !slices.Contains(existing.After, dep) {
			return conflict
		}
	}
	if len(blockers) == 0 {
		return nil
	}
	rows, err := list(ctx, existing.ID)
	if err != nil {
		return err
	}
	for _, ref := range blockers {
		if !slices.ContainsFunc(rows, func(row db.TodoBlockerRow) bool {
			return row.Kind == PRMerged && SameTarget(row.Kind, row.TargetRef, ref) &&
				row.State != db.TodoBlockerStateCancelled
		}) {
			return conflict
		}
	}
	return nil
}
