package assistantwire

import "testing"

// Antigravity streams an exhausted model quota as the turn's only reply, in one of two one-line shapes (#53376).
func TestAgyExhaustedTextIsTheWholeReply(t *testing.T) {
	const line = "You have exhausted your quota on this model."
	const executor = "agent executor error: generating and executing: Error 429, Message: " + line + ", Status: RESOURCE_EXHAUSTED, Details: []"
	for _, text := range []string{
		line,
		"\n⚠ " + line + "\n",
		"⚠️ " + line,
		"API Error: " + line,
		"RESOURCE_EXHAUSTED (code 429): " + line,
		"⚠ You have exhausted your capacity on this model. Your quota will reset after 3h22m.",
		"You have exhausted your capacity on this model. Resets in 2h.",
		"\n⚠ " + executor + "\n",
	} {
		if !AgyExhaustedText(text) || !CutOff(text) {
			t.Errorf("%q: AgyExhaustedText = %v, CutOff = %v, want both", text, AgyExhaustedText(text), CutOff(text))
		}
	}
	for _, text := range []string{
		"",
		"The job failed: " + line,
		"> ⚠ " + line,
		line + " That is what one job said; its rerun passed.",
		"⚠ " + line + "\n\nThat is what one job said.",
		"Report\n⚠ " + line,
		"⚠ Careful: you have exhausted your quota on this model.",
		"You have exhausted your quota on this model family.",
		executor,
		"⚠ " + executor + "\nNext steps",
		"⚠ " + executor + " is what one job said; its rerun passed.",
		"⚠ agent executor error: generating and executing: Error 400, Message: bad request, Status: INVALID_ARGUMENT, Details: []",
	} {
		if AgyExhaustedText(text) || CutOff(text) {
			t.Errorf("%q: AgyExhaustedText = %v, CutOff = %v, want neither", text, AgyExhaustedText(text), CutOff(text))
		}
	}
}
