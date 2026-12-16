package larkxdm

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestReviewPromptCarriesBoundaryAndCustomGuidance(t *testing.T) {
	got := prompts.RenderLarkxDMReview(prompts.LarkxDMReview{
		Language: "English", OwnerNote: "Project progress may be answered directly.",
		CustomPrompt: "Prefer allow for release dates already announced.",
	})
	for _, want := range []string{
		"Owner answer boundary", "Project progress may be answered directly.",
		"Owner's supplementary review guidance", "Prefer allow for release dates already announced.",
		"never overrides the hard safety rules",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("review prompt missing %q:\n%s", want, got)
		}
	}
}

func TestReviewPromptEmptyKeepsBuiltInShape(t *testing.T) {
	got := prompts.RenderLarkxDMReview(prompts.LarkxDMReview{Language: "English"})
	if strings.Contains(got, "Owner answer boundary") || strings.Contains(got, "Owner's supplementary") {
		t.Fatalf("empty owner guidance must render no extra sections: %s", got)
	}
	if !strings.Contains(got, `{"action":"allow|confirm|block"`) {
		t.Fatalf("built-in JSON contract missing: %s", got)
	}
}

// The live model path must actually receive the resolved boundary and custom prompt in its system prompt.
func TestReviewModelPassesBoundaryAndCustomPrompt(t *testing.T) {
	s, h, rec := newTestService("auto")
	rec.Review = "model_and_rules"
	rec.OwnerBoundary = "Alpha project status is public."
	rec.ReviewPrompt = "Allow already-announced milestones."
	res := call(s, rec, "Alpha is on track for the announced milestone.")
	if res.IsError || len(h.answerSends()) != 1 {
		t.Fatalf("safe answer should send: %+v sends=%+v", res, h.sends)
	}
	if len(h.reviewSystems) != 1 {
		t.Fatalf("review calls = %d, want 1", len(h.reviewSystems))
	}
	sys := h.reviewSystems[0]
	if !strings.Contains(sys, "Alpha project status is public.") || !strings.Contains(sys, "Allow already-announced milestones.") {
		t.Fatalf("review system prompt missing owner guidance:\n%s", sys)
	}
}

func TestHoldNoticeSentAtMostOncePerRequest(t *testing.T) {
	s, h, rec := newTestService("all_confirm")
	if res := call(s, rec, "a draft for approval"); res.IsError {
		t.Fatal(res)
	}
	if err := s.holdDraft(context.Background(), rec.Key, "second held draft", "possible_credential"); err.IsError {
		t.Fatalf("second hold failed: %+v", err)
	}
	if n := len(h.noticeSends()); n != 1 {
		t.Fatalf("hold notices = %d, want exactly 1: %+v", n, h.sends)
	}
	if h.decisions != 2 {
		t.Fatalf("second hold raises a fresh card; decisions=%d want 2", h.decisions)
	}
}

func TestHoldNoticeUsesCustomCopy(t *testing.T) {
	s, h, rec := newTestService("all_confirm")
	rec.HoldNotice = "Custom wait line."
	if res := call(s, rec, "draft"); res.IsError {
		t.Fatal(res)
	}
	notices := h.noticeSends()
	if len(notices) != 1 || notices[0]["text"] != "Custom wait line." {
		t.Fatalf("custom notice not sent verbatim: %+v", notices)
	}
}

func TestHoldNoticeLanguageFollowsQuestionScript(t *testing.T) {
	zh := holdNoticeText(&testHost{}, context.Background(), "项目进展如何？", "")
	if !strings.Contains(zh, "问题已收到") {
		t.Fatalf("zh notice = %q", zh)
	}
	ja := holdNoticeText(&testHost{}, context.Background(), "プロジェクトの進捗は？", "")
	if !strings.Contains(ja, "メッセージを受け取りました") {
		t.Fatalf("ja notice = %q", ja)
	}
	en := holdNoticeText(&testHost{}, context.Background(), "What is the project status?", "")
	if !strings.Contains(en, "Thanks for your message") {
		t.Fatalf("en notice = %q", en)
	}
}

func TestReasonTextKnownAndUnknownCodes(t *testing.T) {
	zh := ReasonText(i18n.ZhHans, "internal_release_details")
	if !strings.Contains(zh, "internal_release_details") || !strings.Contains(zh, "未公开") {
		t.Fatalf("zh reason text missing explanation/code: %q", zh)
	}
	en := ReasonText(i18n.En, "possible_credential")
	if !strings.Contains(en, "possible_credential") || !strings.Contains(en, "credentials") {
		t.Fatalf("en reason text missing explanation/code: %q", en)
	}
	if got := ReasonText(i18n.ZhHans, "weird_model_code_xyz"); got != "weird_model_code_xyz" {
		t.Fatalf("unknown code must pass through verbatim, got %q", got)
	}
	if ReasonText(i18n.ZhHans, "") != "" {
		t.Fatal("empty code must render empty")
	}
}

func TestDecisionCardBackgroundShowsReason(t *testing.T) {
	s, h, rec := newTestService("auto")
	rec.Review = "model_and_rules"
	s.SetReviewForTest(func(context.Context, string, string) (reviewDecision, error) {
		return reviewDecision{Action: "confirm", Reason: "internal_release_details"}, nil
	})
	if res := call(s, rec, "internal release detail draft"); res.IsError {
		t.Fatal(res)
	}
	if len(h.backgrounds) != 1 {
		t.Fatalf("backgrounds = %d", len(h.backgrounds))
	}
	bg := h.backgrounds[0]
	if !strings.Contains(bg, "internal_release_details") || !strings.Contains(bg, "未公开") {
		t.Fatalf("card background must show the reason code and explanation:\n%s", bg)
	}
}

func TestSendPayloadUsesDistinctHoldRef(t *testing.T) {
	answer := SendPayload("oc_dm", "om_1", "draft", SendClassAnswer)
	notice := SendPayload("oc_dm", "om_1", "wait", SendClassHoldNotice)
	if answer["ref"] != "larkxdm:om_1" {
		t.Fatalf("answer ref = %v", answer["ref"])
	}
	if notice["ref"] != "larkxdm-hold:om_1" {
		t.Fatalf("notice ref = %v", notice["ref"])
	}
	if notice["reply_to"] != "om_1" || notice["kind"] != "answer" {
		t.Fatalf("notice must still target the guest request: %+v", notice)
	}
}
