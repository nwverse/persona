package assistantwire

import (
	"encoding/json"
	"testing"
)

// kb.history.sources.<source>.media is a closed set: "on", "off" or unset. Only "off" stops history attachment
// fetches; unset and anything else keep the connector's capability, so a typo never turns attachments off.
func TestKBHistoryMediaClosedSet(t *testing.T) {
	for _, tc := range []struct {
		src    KBHistorySource
		wire   string
		allows bool
	}{
		{KBHistorySource{}, `{}`, true},
		{KBHistorySource{Media: KBHistoryMediaOn}, `{"media":"on"}`, true},
		{KBHistorySource{Media: KBHistoryMediaOff}, `{"media":"off"}`, false},
	} {
		b, err := json.Marshal(tc.src)
		if err != nil || string(b) != tc.wire {
			t.Fatalf("marshal %+v = %s, %v; want %s", tc.src, b, err, tc.wire)
		}
		var back KBHistorySource
		if err := json.Unmarshal(b, &back); err != nil || back.Media != tc.src.Media || back.Media.Allows() != tc.allows {
			t.Fatalf("round trip of %s = %+v, %v; want media %q allowing %v", b, back, err, tc.src.Media, tc.allows)
		}
	}
	var unknown KBHistorySource
	if err := json.Unmarshal([]byte(`{"media":"maybe"}`), &unknown); err != nil || !unknown.Media.Allows() {
		t.Fatalf("an unknown media value = %+v, %v; want it to keep attachments", unknown, err)
	}
}
