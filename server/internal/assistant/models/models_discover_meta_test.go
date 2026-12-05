package models

import (
	"encoding/json"
	"slices"
	"testing"
)

// A stored Codex launcher's report is asked about Responses, whatever its stored api.
func TestCapabilityProtocol(t *testing.T) {
	for want, target := range map[string]probeTarget{
		"messages":         {},
		"responses":        {Api: "responses"},
		"chat_completions": {Api: "chat", Kind: "api"},
	} {
		if got := target.CapabilityProtocol(); got != want {
			t.Errorf("%+v: %s, want %s", target, got, want)
		}
	}
	if got := (probeTarget{Agent: "codex"}).CapabilityProtocol(); got != "responses" {
		t.Errorf("codex: %s", got)
	}
}

// A cindy model's output limit, image input, tool calls and reasoning false come in as discovery reads a gateway's;
// its levels as before (the ones Claude Code takes, the default only among them).
func TestCindyModelMetadata(t *testing.T) {
	var m cindyModel
	if err := json.Unmarshal([]byte(`{"id":"example","maxOutputTokens":32000,"supportsImageInput":true,"supportsToolCalls":false,
		"reasoning":true,"reasoningEfforts":["minimal","low","high"],"reasoningDefaultEffort":"high"}`), &m); err != nil {
		t.Fatal(err)
	}
	pm := CindyProviderModel(m)
	if pm.MaxOutputTokens != 32000 || pm.ImageInput == nil || !*pm.ImageInput || pm.ToolCalls == nil || *pm.ToolCalls || pm.NoEffort ||
		!slices.Equal(pm.Efforts, []string{"low", "high"}) || pm.AllEfforts != nil || pm.DefaultEffort != "high" {
		t.Fatalf("%+v", pm)
	}
	if pm := CindyProviderModel(cindyModel{ID: "plain", Reasoning: ptr(false)}); !pm.NoEffort || pm.Efforts != nil {
		t.Fatalf("reasoning false: %+v", pm)
	}
	if pm := CindyProviderModel(cindyModel{ID: "unsaid", ReasoningEfforts: []string{"high"}}); pm.NoEffort || pm.MaxOutputTokens != 0 ||
		pm.ImageInput != nil || pm.ToolCalls != nil {
		t.Fatalf("nothing said: %+v", pm)
	}
}
