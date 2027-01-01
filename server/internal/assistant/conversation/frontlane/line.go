package frontlane

import (
	"context"
	"slices"
	"sync"
)

// parallel is how many messages of one conversation are decided about at once. One more goes to the conversation.
const parallel = 3

// Line keeps the owner's messages in the order they came while the front lane decides about them: one that goes to the
// conversation does so after those before it. The zero Line is ready.
type Line struct {
	recovered sync.Once // the answers an earlier manager did not show
	mu        sync.Mutex
	deciding  map[string][]chan struct{}
}

// enter takes a place behind the messages being decided about now. leave gives it up.
func (l *Line) enter(conversation string) (before []chan struct{}, leave func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deciding == nil {
		l.deciding = map[string][]chan struct{}{}
	}
	before, mine := slices.Clone(l.deciding[conversation]), make(chan struct{})
	l.deciding[conversation] = append(l.deciding[conversation], mine)
	return before, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		close(mine)
		rest := slices.DeleteFunc(l.deciding[conversation], func(c chan struct{}) bool { return c == mine })
		if l.deciding[conversation] = rest; len(rest) == 0 {
			delete(l.deciding, conversation)
		}
	}
}

// wait returns when the messages before have their decision, or when ctx ends.
func wait(ctx context.Context, before []chan struct{}) {
	for _, c := range before {
		select {
		case <-c:
		case <-ctx.Done():
			return
		}
	}
}
