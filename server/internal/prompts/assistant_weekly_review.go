package prompts

// The weekly review's model prompts (internal/modules/weekly-review, docs/assistant/weekly-review.md): a day's digest
// and the review's highlights, next steps and spoken scripts. The evidence goes in the user message as JSON the module
// builds; these are the instructions.

// WeeklyReview carries the owner's language name for the answer (`English`, `日本語`; empty for Simplified Chinese).
type WeeklyReview struct {
	Language string
}

// RenderWeeklyReviewDigest is the system prompt of one day's digest.
func RenderWeeklyReviewDigest(data WeeklyReview) string {
	return render("assistant/weekly_review_digest", data)
}

// RenderWeeklyReviewNarrative is the system prompt of the review's highlights, next steps and scripts.
func RenderWeeklyReviewNarrative(data WeeklyReview) string {
	return render("assistant/weekly_review_narrative", data)
}
