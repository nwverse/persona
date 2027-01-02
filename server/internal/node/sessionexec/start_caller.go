package sessionexec

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

type startCallerKey struct{}

// StartCaller is what a new start knows of whoever asked for it: when that caller stops waiting for the reply, and the
// to-do the manager started it for. The zero StartCaller is a start with neither: nothing bounds its waits but their
// own limits.
type StartCaller struct {
	replyBy time.Time
	todo    string
}

// WithStartCaller records, at the moment a start arrives, how long its caller waits for the reply. within is what the
// request says (reply_within_ms); a to-do's start from a manager that says nothing waits nodeproto.SessionStartSeconds,
// the budget every manager gives it. Any other start without within keeps no reply deadline.
func WithStartCaller(ctx context.Context, received time.Time, within time.Duration, todo string) context.Context {
	if within <= 0 && todo != "" {
		within = nodeproto.SessionStartSeconds * time.Second
	}
	c := StartCaller{todo: todo}
	if within > 0 {
		c.replyBy = received.Add(within)
	}
	return context.WithValue(ctx, startCallerKey{}, c)
}

// StartCallerFrom is the caller WithStartCaller recorded; the zero StartCaller when none was.
func StartCallerFrom(ctx context.Context) StartCaller {
	c, _ := ctx.Value(startCallerKey{}).(StartCaller)
	return c
}

// ReplyBy is when the caller stops waiting for the reply; zero when it did not say and the start is no to-do's.
func (c StartCaller) ReplyBy() time.Time { return c.replyBy }

// Todo is the to-do the manager started this for (todo_creation_id); "" for any other start.
func (c StartCaller) Todo() string { return c.todo }
