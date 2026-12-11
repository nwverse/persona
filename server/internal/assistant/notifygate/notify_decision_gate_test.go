package notifygate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAugmentPhoneNotifyToolsAddsGateArgs(t *testing.T) {
	in := []proto.Tool{
		{
			Name:        "phone_notify",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"body":{"type":"string"}},"required":["title","body"]}`),
		},
		{Name: "phone_device_info", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	got := AugmentPhoneNotifyTools(in)
	var schema map[string]any
	if err := json.Unmarshal(got[0].InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal augmented phone_notify schema: %v", err)
	}
	props, _ := schema["properties"].(map[string]any)
	if props["push_level"] == nil || props["owner_quote"] == nil || props["title"] == nil || props["body"] == nil {
		t.Fatalf("augmented phone_notify properties = %+v, want push_level, owner_quote, title, body", props)
	}
	// Original slice must not be mutated.
	var origSchema map[string]any
	_ = json.Unmarshal(in[0].InputSchema, &origSchema)
	if origProps, _ := origSchema["properties"].(map[string]any); origProps["owner_quote"] != nil {
		t.Fatalf("original phone_notify schema was mutated: %+v", origProps)
	}

	// Both phone_notify and notify_user schemas must align with default-on push grading:
	// omitting push_level selects the server default, while explicit P1 is held under grading.
	checkPushLevelDesc := func(name string, raw json.RawMessage) {
		t.Helper()
		var sc map[string]any
		if err := json.Unmarshal(raw, &sc); err != nil {
			t.Fatalf("%s schema unmarshal: %v", name, err)
		}
		p, _ := sc["properties"].(map[string]any)
		pl, _ := p["push_level"].(map[string]any)
		desc, _ := pl["description"].(string)
		if !strings.Contains(desc, "Omit for default") || !strings.Contains(desc, "P1: hold") {
			t.Fatalf("%s push_level description = %q, want omit-for-default and P1-hold guidance", name, desc)
		}
		if strings.Contains(desc, "P1 (default)") || strings.Contains(desc, "P1 otherwise") {
			t.Fatalf("%s push_level description still tells callers to pass P1 as default: %q", name, desc)
		}
	}
	checkPushLevelDesc("phone_notify", got[0].InputSchema)
	checkPushLevelDesc("notify_user", prompts.Tool("notify_user", "").InputSchema)
}
