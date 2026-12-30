package kbwire

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/rpc"
)

// ConversationFailure names where reading or sending a conversation stopped.
// Its text is safe to log: it never includes the wrapped error's message,
// which may quote a transcript.
type ConversationFailure struct {
	Step  string
	Class string
	Err   error
}

func (f *ConversationFailure) Error() string { return "step=" + f.Step + " class=" + f.Class }
func (f *ConversationFailure) Unwrap() error { return f.Err }

// ConversationRefused is a failure decided here, without an underlying error.
func ConversationRefused(step, class string) error {
	return &ConversationFailure{Step: step, Class: class, Err: ErrSourceEventGap}
}

// ConversationStep records the step that returned err. An inner step wins.
func ConversationStep(step string, err error) error {
	var known *ConversationFailure
	if err == nil || errors.As(err, &known) {
		return err
	}
	class := fmt.Sprintf("%T", err)
	var remote *rpc.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		class = "timeout"
	case errors.Is(err, context.Canceled):
		class = "cancelled"
	case errors.As(err, &remote):
		class = "rpc_" + remote.Code
	case errors.Is(err, ErrSourceEventGap):
		class = "incomplete"
	case errors.Is(err, ErrRetainClassificationChanged):
		class = "selection_changed"
	}
	return &ConversationFailure{Step: step, Class: class, Err: err}
}
