package assistant

import "testing"

// Who refused a gated command: what the owner wrote on its card stays theirs, and so does a refusal without words. The rest is the gate's.
func TestGateRefusalNamesWhoRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		denied     bool
		note, want string
		owners     bool
	}{
		"the owner, with words":        {true, "Send it to the other group.", "Send it to the other group.", true},
		"the owner, without":           {true, "", "Not agreed.", true},
		"the owner, on a second card":  {false, "Not this one.", "Not this one.", true},
		"the gate, or nobody answered": {false, "", "Not agreed.", false},
	} {
		if got := GateRefusal(tc.denied, tc.note, "Not agreed."); got.Message != tc.want || (got.Reason == "") != tc.owners {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
