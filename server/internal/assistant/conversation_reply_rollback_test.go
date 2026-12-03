package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestConversationReplyLegacyCardsRetiredOnRollback covers the #21098 revert:
// conversation_reply fallback rows persisted by the withdrawn feature must not
// come back as Needs you cards after the upgrade.
func TestConversationReplyLegacyCardsRetiredOnRollback(t *testing.T) {
	for _, alreadyUp := range []bool{false, true} {
		t.Run(map[bool]string{false: "db_only", true: "hub_card_still_up"}[alreadyUp], func(t *testing.T) {
			f := newFakeHub()
			f.sessions["box"] = nil
			st := &workMemStore{}
			ctx := context.Background()
			now := time.Now().UTC()
			w := proto.WorkState{By: legacyConversationReplyBy, Phase: proto.WorkBlocked, On: proto.WaitUser,
				TurnAt: now, InteractionID: "legacy-prose", Questions: []proto.Question{{Question: "Shall I proceed?"}}}
			e := db.SessionWork{MachineID: "box", SessionID: "lead", TurnAt: now, UpdatedAt: now,
				InteractionID: w.InteractionID, Work: w}
			if err := st.PutSessionWork(ctx, e); err != nil {
				t.Fatal(err)
			}
			if alreadyUp {
				c := stopped("lead", "Shall I proceed?")
				f.mu.Lock()
				f.hubCards = []proto.Interaction{workCard("box", c, w, e.InteractionID)}
				f.mu.Unlock()
			}
			s := newServiceOn(t, f, st)
			if !s.loadWork(ctx) {
				t.Fatal("load failed")
			}
			if cards := s.workCards(); len(cards) != 0 {
				t.Fatalf("legacy fallback card restored: %+v", cards)
			}
			restored := entryOf(t, s, "lead")
			if restored.InteractionID != "" || restored.Work.Phase != "" || restored.WakeAt != nil {
				t.Fatalf("legacy pending state retained: %+v", restored)
			}
			if ix, keep := s.cardBack(s.newWorkView(ctx), e, now); ix != nil || keep {
				t.Fatalf("legacy card can return: %+v keep=%v", ix, keep)
			}
			// A second manager start must stay clean (the retired row was saved).
			restarted := newServiceOn(t, f, st)
			if !restarted.loadWork(ctx) {
				t.Fatal("reload failed")
			}
			if cards := restarted.workCards(); len(cards) != 0 {
				t.Fatalf("legacy fallback card restored after restart: %+v", cards)
			}
		})
	}
}
