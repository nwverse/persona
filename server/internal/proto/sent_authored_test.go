package proto

import (
	"strings"
	"testing"
)

func TestSentAuthoredAndToneCardID(t *testing.T) {
	for _, a := range SentAuthoreds {
		if !a.Valid() || a.String() != string(a) {
			t.Errorf("SentAuthored(%q): Valid %v String %q", a, a.Valid(), a.String())
		}
	}
	for _, bad := range []SentAuthored{"", "Model", "assistant", "bot"} {
		if bad.Valid() {
			t.Errorf("SentAuthored(%q).Valid() = true, want false", bad)
		}
	}
	if !SentAuthoredModel.ByModel() || !SentAuthoredModelEdited.ByModel() || SentAuthoredOwner.ByModel() || SentAuthored("").ByModel() ||
		SentAuthored("someone_new").ByModel() {
		t.Error("ByModel: only model and model_edited are the model's")
	}
	long := strings.Repeat("x", ToneCardIDMost)
	for _, ok := range []ToneCardID{"warm-brief", "card:2026/1", ToneCardID(long), ToneCardID(strings.Repeat("é", ToneCardIDMost))} {
		if !ok.Valid() || ok.String() != string(ok) {
			t.Errorf("ToneCardID(%q).Valid() = false, want true", ok)
		}
	}
	for _, bad := range []ToneCardID{"", " card", "card ", "a\nb", "a\x00b", ToneCardID(long + "x"), ToneCardID("\xff")} {
		if bad.Valid() {
			t.Errorf("ToneCardID(%q).Valid() = true, want false", bad)
		}
	}
}
