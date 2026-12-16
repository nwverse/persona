package turnresume

import (
	"context"
	"encoding/json"
)

// HandleResumeRPC decodes, verifies and arms one manager resume RPC, returning
// the context carrying the fenced request.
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

// HandleAnswerAgainRPC validates and arms an ordinary empty-turn re-ask RPC.
func HandleAnswerAgainRPC(ctx context.Context, raw json.RawMessage, sessionID, newSessionID string) (context.Context, error) {
	after, err := DecodeAnswerAgain(raw, sessionID, newSessionID)
	if err != nil {
		return ctx, err
	}
	return WithAnswerAgain(ctx, after), nil
}
