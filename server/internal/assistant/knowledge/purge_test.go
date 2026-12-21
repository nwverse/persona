package knowledge

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// Exercise the same bus deletion and pushed items path used by the manager.
func TestKBPurgeFencesReadsAndLateRetain(t *testing.T) {
	ctx := t.Context()
	st := newKBStore()
	s := kbServiceOn(t, newFakeHub(), st, t.TempDir(), nil)
	e := kbEng(t, s)
	if err := e.Store.PutChat(&kb.Chat{ID: "erase-chat", Name: "Erase", Source: "erase"}); err != nil {
		t.Fatal(err)
	}
	var old assistantwire.PolicyEpoch
	i, err := memorypurge.Accept(ctx, st, "request", assistantwire.PurgeSelector{Source: "erase"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx); !errors.Is(err, ErrKBNotOpen) {
		t.Fatalf("archive visible behind fence: %v", err)
	}
	raw, _ := json.Marshal(assistantwire.KBForget{Source: "erase", PurgeID: i.Tombstone.ID})
	out, _, err := s.Request(ctx, assistantwire.MethodKBForget, raw)
	if err != nil || out.(assistantwire.KBForgotten).Chats != 1 {
		t.Fatalf("legacy bus deletion: %v %v", out, err)
	}
	l, err := memorypurge.Load(ctx, st)
	if err != nil || l.Intents["request"].Phase != assistantwire.PurgeComplete {
		t.Fatalf("local receipt: %+v %v", l, err)
	}
	late := assistantwire.KBItemsPutParams{
		Connector: "erase", PolicyEpoch: &old, Items: []kbwire.Item{{Kind: kb.KindDoc, ID: "stale", Title: "Stale"}},
	}
	if _, err := s.PutItems(ctx, late); !errors.Is(err, memorypurge.ErrRevoked) {
		t.Fatalf("late retain: %v", err)
	}
	if _, ok := e.Store.Item(kb.KindDoc, "stale"); ok {
		t.Fatal("late result wrote an item")
	}
	if _, err := s.Get(ctx); err != nil {
		t.Fatalf("clean archive could not reopen: %v", err)
	}
	again, _, err := s.Request(ctx, assistantwire.MethodKBForget, raw)
	if err != nil || again != out {
		t.Fatalf("same request lost its result: %v %v", again, err)
	}
}
