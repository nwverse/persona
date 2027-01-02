package toolcaps_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolcaps"
)

func declareAsk(t *testing.T, name string, class toolcaps.QuestionClass) {
	t.Helper()
	toolcaps.RegisterForTest(t, name, toolcaps.CapsForTest(toolcaps.RoundDenied(), toolcaps.KnowledgeNone(), class))
}

func TestSyntheticAskDrivesExistingCardLifecycle(t *testing.T) {
	const name = "declaration_probe_lifecycle_ask"
	ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: name, ToolInput: []byte(`{"decision_scope":"internal"}`), Questions: []proto.Question{{Question: "Continue?"}}}
	if cardpolicy.InternalAsk(ix) {
		t.Fatal("undeclared synthetic ask entered the internal-ask lifecycle")
	}
	if cardpolicy.OwnersOwnCard(ix, "") {
		t.Fatal("undeclared synthetic ask became an owner card")
	}
	declareAsk(t, name, toolcaps.QuestionAsk())
	if !cardpolicy.InternalAsk(ix) {
		t.Fatal("declared synthetic ask did not enter InternalAsk")
	}
	if cardpolicy.OwnersOwnCard(ix, "") {
		t.Fatal("internal ask without an owner source must not become owner-owned")
	}
	toolcaps.UnregisterForTest(name)
	if cardpolicy.InternalAsk(ix) {
		t.Fatal("removing the declaration left an old-name fallback in InternalAsk")
	}
}

func TestSyntheticAskExpiryAndStandingEligibilityUseDeclaration(t *testing.T) {
	const name = "declaration_probe_expiry_ask"
	now := time.Now()
	ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: name, ExpiresAt: now.Add(-time.Minute), Questions: []proto.Question{{Question: "Continue?"}}}
	if askround.QuestionExpired(ix, "", now) {
		t.Fatal("unknown synthetic question used ask expiry")
	}
	if !cardpolicy.StandingCardCandidate(ix) {
		t.Fatal("an ordinary unknown question should remain eligible for standing evaluation")
	}
	declareAsk(t, name, toolcaps.QuestionAsk())
	if !askround.QuestionExpired(ix, "", now) {
		t.Fatal("declared synthetic ask did not use ask expiry")
	}
	if cardpolicy.StandingCardCandidate(ix) {
		t.Fatal("ask-style questions must not become standing confirmation candidates")
	}
	toolcaps.UnregisterForTest(name)
	if askround.QuestionExpired(ix, "", now) {
		t.Fatal("removing the declaration left an ask-expiry fallback")
	}
	if !cardpolicy.StandingCardCandidate(ix) {
		t.Fatal("removing the declaration did not restore ordinary standing eligibility")
	}
}

func TestSyntheticWorkAndTriageDriveManagerPolicies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		class toolcaps.QuestionClass
	}{
		{"work", toolcaps.QuestionWork()},
		{"triage", toolcaps.QuestionTriage()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const name = "declaration_probe_work"
			ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: name, Questions: []proto.Question{{Question: "Stop?"}}}
			if cardpolicy.MayBeRuleUserWorkCard(ix) {
				t.Fatal("undeclared class became rule-user work")
			}
			declareAsk(t, name, tc.class)
			if !cardpolicy.MayBeRuleUserWorkCard(ix) {
				t.Fatal("declared work class did not become rule-user work")
			}
			if !cardpolicy.ManagerOwnedQuestion("question", toolcaps.ForQuestion(name)) {
				t.Fatal("work class lost manager-owned persistence")
			}
			toolcaps.UnregisterForTest(name)
			if cardpolicy.MayBeRuleUserWorkCard(ix) {
				t.Fatal("removing the declaration left a work-name fallback")
			}
		})
	}
}

func TestSyntheticParkRequiresPermissionAndDeclaration(t *testing.T) {
	const name = "declaration_probe_park"
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: name}
	if approvaldurable.ParkWatchOwnCard(ix) {
		t.Fatal("unknown park card recognized")
	}
	declareAsk(t, name, toolcaps.QuestionPark())
	if !approvaldurable.ParkWatchOwnCard(ix) {
		t.Fatal("declared park permission not recognized")
	}
	ix.Kind = proto.IxQuestion
	if approvaldurable.ParkWatchOwnCard(ix) {
		t.Fatal("park class bypassed the permission-kind requirement")
	}
	toolcaps.UnregisterForTest(name)
	ix.Kind = proto.IxPermission
	if approvaldurable.ParkWatchOwnCard(ix) {
		t.Fatal("removing park declaration left a hidden name fallback")
	}
}
