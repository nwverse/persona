package record

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func movedReplyPolicyTestConfig() *assistantwire.InboxReplyPolicyConfig {
	return &assistantwire.InboxReplyPolicyConfig{
		Enabled: true, Revision: "test-v1", Sources: []string{"lark"},
		Categories: map[string]string{
			"personal_transaction": "owner_only", "security_compliance": "owner_only",
			"approval_permission": "owner_only", "decision_delegation": "owner_only",
			"technical_qa": "bot", "research": "bot", "alert_triage": "bot", "ppe_deploy": "bot", "mr_precheck": "bot",
			"no_reply": "no_reply", "ordinary_coordination": "owner_draft", "logistical_followup": "owner_draft",
			"acknowledgement": "owner_draft", "other_owner_reply": "owner_draft", "unknown": "owner_only",
		},
	}
}

func TestInboxReplyPolicyReviewedBitIsAnIndependentAuthorizationBinding(t *testing.T) {
	cfg := movedReplyPolicyTestConfig()
	cfg.RequireIndependentReview = true
	policy := CompileReplyPolicy(cfg)
	unreviewed := &InboxReplyPolicySnapshot{Category: "ordinary_coordination", Route: ReplyRouteOwnerDraft, ContentVersion: "synthetic-content", PolicyRevision: policy.Revision()}
	reviewed := CloneReplyPolicySnapshot(unreviewed)
	reviewed.Reviewed = true
	if err := policy.AllowsOwnerDraft(reviewed, reviewed.ContentVersion); err != nil {
		t.Fatalf("test setup rejected a fully reviewed snapshot: %v", err)
	}
	if err := policy.AllowsOwnerDraft(unreviewed, unreviewed.ContentVersion); err == nil {
		t.Fatal("review-required policy accepted a snapshot differing only by Reviewed=false")
	}
	if SameReplyPolicyBinding(unreviewed, reviewed) {
		t.Fatal("reply-policy binding ignored a Reviewed-only difference")
	}
	if !SameReplyPolicyBinding(reviewed, CloneReplyPolicySnapshot(reviewed)) {
		t.Fatal("test setup did not retain identical reviewed bindings")
	}
	withoutReview := cfg
	withoutReview.RequireIndependentReview = false
	if CompileReplyPolicy(withoutReview).Revision() == policy.Revision() {
		t.Fatal("independent_review did not participate in the effective policy revision")
	}
}

func TestInboxReplyPolicyContentVersionIncludesSourcesAndTruncation(t *testing.T) {
	base := movedReplyPolicyTestItem("lark:review13-version", "100", "Synthetic content-version input")
	cfg := movedReplyPolicyTestConfig()
	cfg.Sources = []string{"lark", "mail"}
	policy := CompileReplyPolicy(cfg)
	baseVersion := ReplyPolicyContentVersion(base)
	if baseVersion == "" {
		t.Fatal("test setup produced an empty content version")
	}
	sourceChanged := *base
	sourceChanged.ReplyContentSources = []string{"mail"}
	if !policy.AppliesTo(base) || !policy.AppliesTo(&sourceChanged) || ReplyPolicyContextTruncated(base) != ReplyPolicyContextTruncated(&sourceChanged) {
		t.Fatal("source-only version fixture changed an applicability or truncation fence")
	}
	if got := ReplyPolicyContentVersion(&sourceChanged); got == baseVersion {
		t.Fatal("replyPolicyContentVersion ignored a Sources-only change")
	}
	truncated := *base
	truncated.ReplyContextTruncated = true
	if !slices.Equal(ReplyPolicySourceSet(base), ReplyPolicySourceSet(&truncated)) || policy.AppliesTo(base) != policy.AppliesTo(&truncated) {
		t.Fatal("truncation-only version fixture changed source applicability")
	}
	if got := ReplyPolicyContentVersion(&truncated); got == baseVersion {
		t.Fatal("replyPolicyContentVersion ignored a Truncated-only change")
	}
}

func movedReplyPolicyTestItem(id, last, text string) *InboxItem {
	now := time.Now().UTC()
	return &InboxItem{
		ID:        id,
		Source:    "lark",
		Kind:      "dm",
		Account:   "feishu",
		Title:     "Example contact",
		Sender:    "Example contact",
		Preview:   text,
		Last:      last,
		Count:     1,
		StartedAt: now.Add(-time.Minute),
		UpdatedAt: now,
		Tier:      TierAction,
		TriagedAt: last,
		Summary:   "Example request",
		Context:   "Example contact: " + text,
		Lark:      &assistantwire.InboxLark{AccountID: 1, FeedID: "feed-" + id, StartPosition: last},
	}
}

func TestInboxReplyPolicyRoutes(t *testing.T) {
	cfg := movedReplyPolicyTestConfig()
	cfg.Sources = []string{"lark"}
	tests := []struct{ category, want string }{
		{"personal_transaction", ReplyRouteOwnerOnly}, {"security_compliance", ReplyRouteOwnerOnly},
		{"approval_permission", ReplyRouteOwnerOnly}, {"decision_delegation", ReplyRouteOwnerOnly},
		{"technical_qa", ReplyRouteBot}, {"research", ReplyRouteBot}, {"alert_triage", ReplyRouteBot}, {"ppe_deploy", ReplyRouteBot}, {"mr_precheck", ReplyRouteBot},
		{"ordinary_coordination", ReplyRouteOwnerDraft}, {"logistical_followup", ReplyRouteOwnerDraft}, {"acknowledgement", ReplyRouteOwnerDraft},
		{"no_reply", ReplyRouteNoReply}, {"unknown", ReplyRouteOwnerOnly}, {"", ReplyRouteOwnerOnly}, {"not-a-category", ReplyRouteOwnerOnly},
	}
	for _, tc := range tests {
		if got := ReplyRoute(tc.category, cfg); got != tc.want {
			t.Errorf("ReplyRoute(%q) = %q, want %q", tc.category, got, tc.want)
		}
	}
	if got := ReplyRoute("ordinary_coordination", assistantwire.InboxReplyPolicyConfig{}); got != "" {
		t.Fatalf("nil policy route = %q, want legacy behavior", got)
	}
	cfg.Enabled = false
	if got := ReplyRoute("ordinary_coordination", cfg); got != "" {
		t.Fatalf("disabled policy route = %q, want legacy behavior", got)
	}

	// Upstream categories are owner-configured rather than a second legacy safety enum. Custom names and route changes
	// are valid, and an empty explicit revision still gets a content digest; the legacy unknown_mode is categories["unknown"].
	cfg = movedReplyPolicyTestConfig()
	cfg.Revision = ""
	cfg.Categories["approval_permission"] = ReplyRouteOwnerDraft
	cfg.Categories["technical_qa"] = ReplyRouteOwnerDraft
	cfg.Categories["unknown"] = ReplyRouteOwnerDraft
	cfg.Categories["no_reply"] = ReplyRouteOwnerDraft
	cfg.Categories["custom_owner_action"] = ReplyRouteOwnerOnly
	if revision := CompileReplyPolicy(cfg).Revision(); revision == "" {
		t.Fatal("digest-only policy revision is empty")
	}
	for _, tc := range []struct{ category, want string }{
		{"approval_permission", ReplyRouteOwnerDraft}, {"technical_qa", ReplyRouteOwnerDraft},
		{"unknown", ReplyRouteOwnerDraft}, {"no_reply", ReplyRouteOwnerDraft},
		{"custom_owner_action", ReplyRouteOwnerOnly}, {"ordinary_coordination", ReplyRouteOwnerDraft},
	} {
		if got := ReplyRoute(tc.category, cfg); got != tc.want {
			t.Errorf("custom mapping %s = %q, want %q", tc.category, got, tc.want)
		}
	}
	unknownRevision := CompileReplyPolicy(cfg).Revision()
	cfg.Categories["unknown"] = ReplyRouteOwnerOnly
	if CompileReplyPolicy(cfg).Revision() == unknownRevision {
		t.Fatal("changing categories[unknown] did not change the effective revision")
	}

	cfg = movedReplyPolicyTestConfig()
	cfg.Categories["research"] = "send"
	if got := ReplyRoute("research", cfg); got != ReplyRouteOwnerOnly {
		t.Fatalf("invalid configured route = %q, want fail-closed owner_only", got)
	}
	if got := ReplyRoute("ordinary_coordination", cfg); got != ReplyRouteOwnerDraft {
		t.Fatalf("one invalid custom route invalidated an unrelated valid category: %q", got)
	}
	if got := ReplyRoute("not-configured-anywhere", cfg); got != ReplyRouteOwnerOnly {
		t.Fatalf("unknown classifier output = %q, want fail-closed owner_only", got)
	}
}
