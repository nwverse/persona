package sessionexec

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestStartCallerReplyBy(t *testing.T) {
	at := time.Date(2026, 12, 27, 19, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		within time.Duration
		todo   string
		want   time.Time
	}{
		"said":                     {within: 90 * time.Second, todo: "todo_a", want: at.Add(90 * time.Second)},
		"said, no to-do":           {within: 90 * time.Second, want: at.Add(90 * time.Second)},
		"a to-do's, not said":      {todo: "todo_a", want: at.Add(nodeproto.SessionStartSeconds * time.Second)},
		"neither (an app's start)": {},
	} {
		c := StartCallerFrom(WithStartCaller(context.Background(), at, tc.within, tc.todo))
		if !c.ReplyBy().Equal(tc.want) || c.Todo() != tc.todo {
			t.Errorf("%s: reply by %v to-do %q, want %v %q", name, c.ReplyBy(), c.Todo(), tc.want, tc.todo)
		}
	}
	if c := StartCallerFrom(context.Background()); !c.ReplyBy().IsZero() || c.Todo() != "" {
		t.Fatalf("no caller: %+v", c)
	}
}
