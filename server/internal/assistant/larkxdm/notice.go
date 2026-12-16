package larkxdm

import (
	"context"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/i18n"
)

// holdNoticeText returns the one-time placeholder shown to the visitor while a draft awaits the owner. A configured
// custom notice is used verbatim; otherwise the localized built-in line is chosen from the visitor's question script
// (Japanese kana, Chinese Han, anything else English), falling back to the owner's hub language when the question
// carries no script signal. A generic all-confirm hold (reason manual_approval_required: no specific rule or model
// finding) uses a neutral line that does not claim the message contained sensitive information; every other hold
// reason uses the wording that references information needing confirmation. The larkx extension appends the
// mandatory AI-reply marker on every guest send.
func holdNoticeText(h Host, ctx context.Context, question, custom, reason string) string {
	if custom = strings.TrimSpace(custom); custom != "" {
		return clipRunes(custom, 500)
	}
	lang := noticeLangFromQuestion(question, h.Lang(ctx))
	key := "assistant-feishu.larkx_dm_hold_notice"
	if reason == "manual_approval_required" {
		key = "assistant-feishu.larkx_dm_hold_notice_all_confirm"
	}
	return i18n.T(lang, key)
}

// noticeLangFromQuestion picks ja for kana, zh-Hans for Han, and en for any other script; a question with no script
// signal (empty or symbols only) keeps the owner's fallback language. It is a deliberately small script heuristic for
// one short notice, not a full language detector.
func noticeLangFromQuestion(question string, fallback i18n.Lang) i18n.Lang {
	var letters, kana, han int
	for _, r := range question {
		if unicode.IsLetter(r) {
			letters++
		}
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.Is(unicode.Han, r):
			han++
		}
	}
	if kana > 0 {
		return i18n.Ja
	}
	if han > 0 {
		return i18n.ZhHans
	}
	if letters == 0 {
		return fallback
	}
	return i18n.En
}
