package inputwire_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStartReplyReadonlyVerification(t *testing.T) {
	for _, tc := range []struct {
		verified proto.OptionalBool
		want     string
	}{
		{proto.BoolUnset, ""},
		{proto.BoolOf(false), "false"},
		{proto.BoolOf(true), "true"},
	} {
		data, err := json.Marshal(inputwire.StartReply{Verified: tc.verified})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if got := string(fields["readonly_report_channel_verified"]); got != tc.want {
			t.Errorf("verification value = %q, want %q in %s", got, tc.want, data)
		}
	}
}

func TestWorkOptionsKeepsConfiguredRuntime(t *testing.T) {
	var opts inputwire.WorkOptions
	if err := json.Unmarshal([]byte(`{"agent_type":"configured-runtime"}`), &opts); err != nil {
		t.Fatal(err)
	}
	if opts.AgentType != "configured-runtime" {
		t.Fatalf("agent type = %q", opts.AgentType)
	}
}

func TestStartEvidenceKeepsFailureTextAndScriptSource(t *testing.T) {
	for _, tc := range []struct {
		kind inputwire.ScriptKind
		want string
	}{{inputwire.ScriptFile, "file"}, {inputwire.ScriptInline, "inline"}, {"", ""}} {
		data, err := json.Marshal(inputwire.StartEvidence{Code: "failed", Error: "line one\nline two", ScriptKind: tc.kind})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]string
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		kind, present := fields["script_kind"]
		if kind != tc.want || present != (tc.want != "") || fields["code"] != "failed" || fields["error"] != "line one\nline two" {
			t.Errorf("evidence for %q: %s", tc.kind, data)
		}
	}
}
