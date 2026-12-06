package assistantwire

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestContextViewInputPushFallsBackOnlyOnOlderHubs(t *testing.T) {
	card := proto.Interaction{ID: "ix_question", Kind: proto.IxQuestion, Private: true,
		ContextView: json.RawMessage(`{"fallback":"The region has one canary host."}`)}
	n := Notification{ID: "notice", Kind: NotifyInput, DeviceID: "computer", SessionID: "chat", Level: LevelP0,
		GateClass: PushGateDecision, Interaction: &card, LinkCovered: true}
	legacy := n.ForContextViewHub(Hello{Locale: "en"})
	if legacy.Kind != NotifyReply || legacy.Interaction != nil || legacy.LinkCovered ||
		legacy.DeviceID != n.DeviceID || legacy.SessionID != n.SessionID || legacy.ID != n.ID || legacy.Level != n.Level ||
		legacy.GateClass != n.GateClass || legacy.RelatedKey != "ix:"+card.ID || legacy.Body != i18n.T(i18n.En, "push.private_card") {
		t.Fatalf("legacy notice = %+v", legacy)
	}
	if modern := n.ForContextViewHub(Hello{ContextViewPush: true}); modern != n {
		t.Fatalf("capable hub must receive the original input notice: %+v", modern)
	}
	card.ContextView = nil
	if ordinary := n.ForContextViewHub(Hello{}); ordinary != n {
		t.Fatalf("ordinary question must keep its input notice: %+v", ordinary)
	}
}
