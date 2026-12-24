package settings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestMeetingCompanionDefaultsAndProjection(t *testing.T) {
	var zero MeetingCompanionSettings
	view := MeetingCompanionProjection(zero)
	if view.MeetingLiveExplainer {
		t.Fatal("meeting_live_explainer must default to false")
	}
	if view.MeetingLiveExplainerContext != "" {
		t.Fatalf("meeting_live_explainer_context default = %q, want empty", view.MeetingLiveExplainerContext)
	}
	if !view.MeetingPrivateAskEnabled {
		t.Fatal("meeting_private_ask_enabled must default to true for backward compatibility")
	}
	if view.MeetingPrivateAskMode != assistantwire.PrivateAskModeDirect {
		t.Fatalf("meeting_private_ask_mode default = %q, want %q", view.MeetingPrivateAskMode, assistantwire.PrivateAskModeDirect)
	}
}

func TestDecodeMeetingCompanionPatch(t *testing.T) {
	var dst MeetingCompanionSettings
	code, err := DecodeMeetingCompanionPatch(
		&dst,
		json.RawMessage(`true`),
		json.RawMessage(`"  Focus on distributed consensus\r\nand storage engines  "`),
		json.RawMessage(`false`),
		json.RawMessage(`"main_chat"`),
	)
	if code != "" || err != nil {
		t.Fatalf("valid patch failed: code=%q err=%v", code, err)
	}
	var saved MeetingCompanionSettings
	ApplyMeetingCompanionPatch(&saved, dst)
	view := MeetingCompanionProjection(saved)
	if !view.MeetingLiveExplainer || view.MeetingPrivateAskEnabled || view.MeetingPrivateAskMode != assistantwire.PrivateAskModeMainChat {
		t.Fatalf("unexpected projection: %+v", view)
	}
	if view.MeetingLiveExplainerContext != "Focus on distributed consensus\nand storage engines" {
		t.Fatalf("normalized context = %q", view.MeetingLiveExplainerContext)
	}

	// Partial patch preserves untouched fields.
	var partial MeetingCompanionSettings
	code, err = DecodeMeetingCompanionPatch(&partial, nil, nil, nil, json.RawMessage(`"direct"`))
	if code != "" || err != nil {
		t.Fatalf("partial patch failed: code=%q err=%v", code, err)
	}
	ApplyMeetingCompanionPatch(&saved, partial)
	view = MeetingCompanionProjection(saved)
	if !view.MeetingLiveExplainer || view.MeetingPrivateAskEnabled || view.MeetingPrivateAskMode != assistantwire.PrivateAskModeDirect {
		t.Fatalf("partial projection mutated untouched fields: %+v", view)
	}

	// Invalid payloads fail with explicit error codes.
	cases := []struct {
		name                             string
		exp, expCtx, privOn, privMode    string
		wantCode                         string
	}{
		{"null explainer", "null", "", "", "", CodeBadMeetingExplainer},
		{"string explainer", `"true"`, "", "", "", CodeBadMeetingExplainer},
		{"null context", "", "null", "", "", CodeBadMeetingExplainer},
		{"overlong context", "", `"` + strings.Repeat("x", MaxMeetingExplainerContextRunes+1) + `"`, "", "", CodeBadMeetingExplainer},
		{"null private enabled", "", "", "null", "", CodeBadMeetingPrivateAsk},
		{"int private enabled", "", "", "1", "", CodeBadMeetingPrivateAsk},
		{"invalid mode", "", "", "", `"auto"`, CodeBadMeetingPrivateAsk},
		{"empty mode", "", "", "", `""`, CodeBadMeetingPrivateAsk},
		{"null mode", "", "", "", "null", CodeBadMeetingPrivateAsk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := func(s string) json.RawMessage {
				if s == "" {
					return nil
				}
				return json.RawMessage(s)
			}
			var tmp MeetingCompanionSettings
			gotCode, gotErr := DecodeMeetingCompanionPatch(&tmp, raw(tc.exp), raw(tc.expCtx), raw(tc.privOn), raw(tc.privMode))
			if gotCode != tc.wantCode || gotErr == nil {
				t.Fatalf("got (%q, %v), want code %q and error", gotCode, gotErr, tc.wantCode)
			}
		})
	}
}
