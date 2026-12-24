package prompts

import (
	"strconv"
	"strings"
	"testing"
)

func TestKBItemsInputRendersBodyEvidence(t *testing.T) {
	preview := "Synthetic opening evidence\nSecond source line"
	in := KBItemsInput{Items: []KBItem{
		{
			Key: "docs/synthetic", Kind: "docs", Title: "Synthetic document",
			Signals: []string{"mentions", "authored"}, BodyBytes: 1234, BodyPreview: preview,
		},
		{Key: "docs/plain", Kind: "docs", Title: "Plain synthetic document"},
	}}
	got := RenderKBItemsInput(in)
	for _, want := range []string{
		"signals=mentions,authored",
		"body_bytes=1234",
		"body_preview=" + strconv.Quote(preview),
		"docs/plain",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendered input does not contain %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "body_preview=") != 1 || strings.Count(got, "body_bytes=") != 1 {
		t.Fatalf("items without evidence must keep the old compact shape:\n%s", got)
	}
}
