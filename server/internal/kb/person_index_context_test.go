package kb

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDerivedPersonIndexReceivesCallerCancellation(t *testing.T) {
	e := testEngine(t, nil)
	at := time.Now().UTC()
	if err := e.Store.PutChat(&Chat{ID: "garden", Kind: "group", Created: at, LastAt: at, People: []string{"contact"}, Tagging: Tagging{Importance: "P1", Relevance: 90, TaggedAt: at}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&Person{ID: "contact", Name: "Contact", Chats: []string{"garden"}, LastSeen: at}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan context.Context, 1)
	e.Index = func(_, _, _ string, _ Tagging, _ string, _ time.Time) {
		t.Error("derived score used the uncancelable index callback")
	}
	e.IndexContext = func(indexCtx context.Context, _, _, _ string, _ Tagging, _ string, _ time.Time) {
		started <- indexCtx
		<-indexCtx.Done()
	}
	ended := make(chan bool, 1)
	go func() { ended <- e.syncDerivedPersonScore(ctx, "contact", at) }()
	select {
	case indexCtx := <-started:
		cancel()
		if !errors.Is(indexCtx.Err(), context.Canceled) {
			t.Fatalf("derived index cancellation = %v", indexCtx.Err())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("derived index callback was not reached")
	}
	select {
	case written := <-ended:
		if !written {
			t.Fatal("derived score was not committed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("derived index ignored cancellation")
	}
}
