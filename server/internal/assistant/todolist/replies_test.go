package todolist

import (
	"context"
	"testing"
	"time"
)

// A request for a query another request is building waits for that build, then reads what it kept; the oldest answer
// goes first past repliesMost; a wait the request leaves gets nothing (single flight, #38442).
func TestRepliesBuildOnceAndKeepTheNewest(t *testing.T) {
	var cache Replies[string]
	entry, finish := cache.Begin(context.Background(), "q")
	if entry != nil || finish == nil {
		t.Fatalf("a first build: entry %v, finish %v", entry, finish != nil)
	}
	got := make(chan *Reply, 1)
	go func() {
		kept, done := cache.Begin(context.Background(), "q") // waits for the build under way
		done(kept)
		got <- kept
	}()
	select {
	case <-got:
		t.Fatal("a second request did not wait for the build under way")
	case <-time.After(20 * time.Millisecond):
	}
	built := &Reply{body: []byte("answer")}
	finish(built)
	if kept := <-got; kept != built || cache.Entry("q") != built {
		t.Fatalf("after the build: the waiter read %v, kept %v", kept, cache.Entry("q"))
	}

	for i := range repliesMost {
		key := string(rune('a' + i))
		_, done := cache.Begin(context.Background(), key)
		done(&Reply{body: []byte(key)})
	}
	if cache.Entry("q") != nil || cache.Entry("a") == nil {
		t.Errorf("the oldest answer should go first: q kept %v, a kept %v", cache.Entry("q") != nil, cache.Entry("a") != nil)
	}

	_, holding := cache.Begin(context.Background(), "busy")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if entry, done := cache.Begin(ctx, "busy"); entry != nil || done != nil {
		t.Errorf("a request gone while it waited got %v, %v", entry, done != nil)
	}
	holding(nil)
	if cache.Entry("busy") != nil {
		t.Error("a build that kept nothing left an answer")
	}
}
