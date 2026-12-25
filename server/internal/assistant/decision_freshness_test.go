package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWhyOwnerFromCardSource(t *testing.T) {
	for src, want := range map[string]string{
		cardDecisionOutward:      "visible_to_others",
		cardDecisionIrreversible: "irreversible",
		cardPlanMoney:            "irreversible",
		cardDecisionOwnerKnows:   "only_owner_knows",
		cardDecisionDirection:    "priority",
		"":                       "",
		"other":                  "",
	} {
		if got := whyOwnerFromCardSource(src); got != want {
			t.Errorf("whyOwnerFromCardSource(%q) = %q, want %q", src, got, want)
		}
	}
}

func TestTodoDecisionWaitingSince(t *testing.T) {
	asked := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	reviewed := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	created := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	if at, ok := todoDecisionWaitingSince(listedTodo{Todo: Todo{ID: "todo_ask_1"}, Ask: &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{AskedAt: asked}}}); !ok || !at.Equal(asked) {
		t.Fatalf("ask waitingSince = %v, %v", at, ok)
	}
	if at, ok := todoDecisionWaitingSince(listedTodo{Todo: Todo{Supervision: &Supervision{Reviews: []TaskReview{{At: reviewed}}}}}); !ok || !at.Equal(reviewed) {
		t.Fatalf("review waitingSince = %v, %v", at, ok)
	}
	if at, ok := todoDecisionWaitingSince(listedTodo{Todo: Todo{ID: "todo_ask_x", CreatedAt: created}}); !ok || !at.Equal(created) {
		t.Fatalf("ask todo waitingSince = %v, %v", at, ok)
	}
	if _, ok := todoDecisionWaitingSince(listedTodo{Todo: Todo{ID: "todo_plain", CreatedAt: created}}); ok {
		t.Fatal("plain todo is not an owner decision")
	}
}
