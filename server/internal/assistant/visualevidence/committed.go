package visualevidence

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
)

// ReadCommittedImage reads bytes committed for one exact ask/slot. Retries after manager
// restart use them instead of depending on the original source path. Errors and invalid bytes
// return nil so the caller keeps the legacy fail-open delivery path.
func ReadCommittedImage(ctx context.Context, store any, todoID string, askedAt time.Time, index int) []byte {
	if askedAt.IsZero() {
		return nil
	}
	st, ok := store.(interface {
		DecisionImageContent(context.Context, string, string, int) (db.DecisionImage, error)
	})
	if !ok {
		return nil
	}
	im, err := st.DecisionImageContent(ctx, todoID, askedAt.UTC().Format(time.RFC3339Nano), index)
	if err != nil || len(im.Data) == 0 {
		return nil
	}
	if _, _, valid := botcard.DetectImageMIME(im.Data); !valid {
		return nil
	}
	return im.Data
}
