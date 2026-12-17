package spacework

import (
	"context"
	"encoding/json"
	"time"
)

// DeletedConversation is the durable tombstone used for Space attribution. It keeps reference identity only.
type DeletedConversation struct {
	Hidden  bool      `json:"hidden_segment,omitempty"`
	Machine string    `json:"machine_id"`
	ID      string    `json:"session_id"`
	Space   string    `json:"space,omitempty"`
	At      time.Time `json:"at"`
}

// DeletionStore reads a computer's deletion tombstones in one batch.
type DeletionStore interface {
	ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error)
}

// CollectDeleted queries each origin computer for its own ID group and merges the tombstones. A computer that cannot
// answer contributes no rows; the fallback serves managers without a durable deletion store.
func CollectDeleted(
	ctx context.Context,
	primary string,
	ids []string,
	origins map[string]string,
	store DeletionStore,
	fallback func(context.Context, string, string) (DeletedConversation, bool, error),
	logf func(string, ...any),
) map[string]DeletedConversation {
	return Collect(primary, ids, origins, func(machine string, want []string) map[string]DeletedConversation {
		out := map[string]DeletedConversation{}
		if store != nil {
			raws, err := store.ConversationDeletions(ctx, machine, want)
			if err != nil {
				if logf != nil {
					logf("conversation spaces: deleted conversations on %s: %v", machine, err)
				}
				return out
			}
			for id, raw := range raws {
				var row DeletedConversation
				if json.Unmarshal(raw, &row) == nil {
					out[id] = row
				}
			}
			return out
		}
		for _, id := range want {
			if row, ok, err := fallback(ctx, machine, id); err == nil && ok {
				out[id] = row
			}
		}
		return out
	})
}
