package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
)

func TestReworkEscalationSettingBoundToPersonaSettings(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t, newFakeHub().withMachine())

	found := false
	for _, o := range s.managedOwnSettings(ctx) {
		if o.Key == "assistant.rework_escalation" {
			found = true
		}
	}
	if !found {
		t.Fatal("assistant.rework_escalation is not offered by persona_settings list")
	}

	setting, ok, err := s.lookupManagedOwnSetting(ctx, "assistant.rework_escalation")
	if err != nil || !ok {
		t.Fatalf("lookup managed setting: ok=%v err=%v", ok, err)
	}

	// An unset document reads as the empty object, which the ladder parses as the off default.
	if got, err := setting.get(ctx); err != nil || got != "{}" {
		t.Fatalf("default get = %q, %v; want {}", got, err)
	}

	// The Tool get path must resolve instead of falling through to the hub "no setting" error.
	r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"get","key":"assistant.rework_escalation"}`), MachineID: "server", SessionID: "c1"})
	if r.IsError || len(r.Content) != 1 || strings.TrimSpace(r.Content[0].Text) != "{}" {
		t.Fatalf("tool get: isErr=%v content=%+v", r.IsError, r.Content)
	}

	// Invalid documents are rejected before any card or write.
	if _, err := setting.set(ctx, json.RawMessage(`{"enabled":true,"ladders":{"dev":["nope"]}}`)); err == nil {
		t.Fatal("invalid ladder cell accepted")
	}
	if _, err := setting.set(ctx, json.RawMessage(`{"top_action":"explode"}`)); err == nil {
		t.Fatal("invalid top_action accepted")
	}

	proposal, err := setting.set(ctx, json.RawMessage(`{"enabled":true}`))
	if err != nil {
		t.Fatalf("prepare enable: %v", err)
	}
	if proposal.apply == nil {
		t.Fatal("enable proposal has no apply")
	}
	if _, err := proposal.apply(ctx); err != nil {
		t.Fatalf("apply enable: %v", err)
	}

	got, err := setting.get(ctx)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil || doc["enabled"] != true {
		t.Fatalf("read-back document = %q err=%v", got, err)
	}

	// The ladder's own reader must see the enabled document with the default ladder.
	cfg, err := reworkescalation.Load(ctx, s.store())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Enabled() {
		t.Fatal("stored document did not resolve to enabled")
	}
	if want := []string{"retry", "next", "stay"}; strings.Join(cfg.Ladder("dev"), ",") != strings.Join(want, ",") {
		t.Fatalf("default ladder = %v, want %v", cfg.Ladder("dev"), want)
	}

	// Submitting the semantically equal document must not raise a change.
	same, err := setting.set(ctx, json.RawMessage(`{"enabled":true,"idle_failure":true}`))
	if err != nil {
		t.Fatalf("equal document prepare: %v", err)
	}
	if same.apply != nil {
		t.Fatal("semantically equal document produced a change proposal")
	}

	// Disabling persists a replacement document the ladder reads as off.
	off, err := setting.set(ctx, json.RawMessage(`{"enabled":false}`))
	if err != nil || off.apply == nil {
		t.Fatalf("prepare disable: %v proposal=%+v", err, off)
	}
	if _, err := off.apply(ctx); err != nil {
		t.Fatalf("apply disable: %v", err)
	}
	cfg, err = reworkescalation.Load(ctx, s.store())
	if err != nil || cfg.Enabled() {
		t.Fatalf("after disable enabled=%v err=%v", cfg.Enabled(), err)
	}
}

func TestReworkEscalationSettingStorelessGet(t *testing.T) {
	ctx := context.Background()
	s := newStorelessService(t, newFakeHub().withMachine())
	setting, ok, err := s.lookupManagedOwnSetting(ctx, "assistant.rework_escalation")
	if err != nil || !ok {
		t.Fatalf("storeless lookup: ok=%v err=%v", ok, err)
	}
	if got, err := setting.get(ctx); err != nil || got != "{}" {
		t.Fatalf("storeless get = %q, %v; want {}", got, err)
	}
}
