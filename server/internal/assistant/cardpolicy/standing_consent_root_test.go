package cardpolicy_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandingAuthorizationRejectsHiddenInstructions(t *testing.T) {
	for _, part := range []string{"option_label", "option_description", "header", "summary", "tool_input", "multiple", "secret", "form"} {
		t.Run(part, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Merge?", Options: []proto.QuestionOption{{Label: "Continue"}, {Label: "Not now"}}}}}
			switch part {
			case "option_label":
				ix.Questions[0].Options[0].Label = "Merge and deploy to production"
			case "option_description":
				ix.Questions[0].Options[0].Description = "Delete the branch"
			case "header":
				ix.Questions[0].Header = "Send a message after merging"
			case "summary":
				ix.Summary = "Merge and spend money"
			case "tool_input":
				ix.ToolInput = json.RawMessage(`{"questions":[{"question":"Merge?"}],"command":"danger"}`)
			case "multiple":
				ix.Questions = append(ix.Questions, proto.Question{Question: "Spend money?"})
			case "secret":
				ix.Secret = true
			case "form":
				ix.Fields = []proto.Field{{Key: "confirmation"}}
			}
			if _, _, _, ok := cardpolicy.StandingInteractionAction(ix); ok {
				t.Fatal("hidden instructions passed confirmation parser")
			}
		})
	}
}

func TestStandingAuthorizationTaskProhibitions(t *testing.T) {
	for _, test := range []struct {
		text, action string
		forbids      bool
	}{
		{"不发布到线上", "deploy-production", true}, // i18n-ignore: task fixture
		{"No production deployment.", "deploy-production", true},
		{"Do not merge; stop at a PR.", "merge", true},
		{"Merge once there are no merge conflicts.", "merge", false},
		{"Merge without asking again.", "merge", false},
		{"Do not deploy. Merge after checks pass.", "merge", false},
		{"Never delete files.", "delete", true},
		{"Do not spend money.", "spend", true},
		{"Do not send messages.", "send", true},
		{"Read-only investigation.", "push", true},
	} {
		if got := cardpolicy.StandingTaskForbids(test.text, test.action); got != test.forbids {
			t.Errorf("%q %s: forbids=%v", test.text, test.action, got)
		}
	}
}

func TestInternalOutboundResolutionCannotReplaceOwnerConsent(t *testing.T) {
	allow := true
	ix := proto.Interaction{ToolName: "agent_send", ExpiresAt: time.Now().Add(time.Minute)}
	for _, tc := range []struct {
		name string
		r    proto.Resolution
		want bool
	}{
		{"owner", proto.Resolution{Allow: &allow}, true},
		{"supervisor", proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}, true},
		{"default", proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByDefault}, false},
		{"late", proto.Resolution{Allow: &allow, Late: true}, false},
		{"cancelled", proto.Resolution{Allow: &allow, Cancel: true}, false},
		{"remembered", proto.Resolution{Allow: &allow, Remembered: true}, false},
		{"expired", proto.Resolution{Allow: &allow, Dismiss: true, Reason: proto.DismissedExpired}, false},
	} {
		if got := cardpolicy.ValidInternalAnswer(ix, tc.r, time.Now()); got != tc.want {
			t.Fatalf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
	ix.OwnerProposal = true
	if cardpolicy.ValidInternalAnswer(ix, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}, time.Now()) {
		t.Fatal("supervisor replaced consent for an isolated data boundary")
	}
}
