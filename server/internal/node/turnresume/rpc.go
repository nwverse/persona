package turnresume

import (
	"context"
	"encoding/json"
)

// HandleResumeRPC decodes, verifies and arms one manager resume RPC, returning
// the context carrying the fenced request. The root method table keeps a
// single call to this so its dispatch file stays thin.
func HandleResumeRPC(ctx context.Context, d Deps, raw json.RawMessage, sessionID, newSessionID string) (context.Context, error) {
	req, err := Decode(raw, sessionID, newSessionID)
	if err != nil {
		return ctx, err
	}
	if err := Current(ctx, d, sessionID, req); err != nil {
		return ctx, err
	}
	return With(ctx, req), nil
}
