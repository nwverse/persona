package turnresume

import (
	"context"
	"encoding/json"
	"errors"
)

type answerAgainKey struct{}

// AnswerAgainGuard is the validated ordinary empty-turn re-ask request.
type AnswerAgainGuard struct {
	After string
}

// DecodeAnswerAgain validates the manager's answer_again RPC shape.
func DecodeAnswerAgain(raw json.RawMessage, sessionID, newSessionID string) (AnswerAgainGuard, error) {
	var guard struct {
		After       string `json:"answer_again_after"`
		OnceID      string `json:"once_id"`
		ClientMsgID string `json:"client_msg_id"`
	}
	if err := json.Unmarshal(raw, &guard); err != nil {
		return AnswerAgainGuard{}, err
	}
	if sessionID == "" || newSessionID != "" || guard.After == "" || guard.OnceID == "" || guard.ClientMsgID != "" {
		return AnswerAgainGuard{}, errors.New("assistant.answer_again needs a guarded send to an existing Assistant conversation")
	}
	return AnswerAgainGuard{After: guard.After}, nil
}

// WithAnswerAgain stores the validated after-id on ctx.
func WithAnswerAgain(ctx context.Context, after string) context.Context {
	return context.WithValue(ctx, answerAgainKey{}, after)
}

// AnswerAgainFrom returns the guarded after-id, or "".
func AnswerAgainFrom(ctx context.Context) string {
	after, _ := ctx.Value(answerAgainKey{}).(string)
	return after
}
