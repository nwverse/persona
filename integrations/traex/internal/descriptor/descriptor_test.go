package descriptor

import (
	"encoding/json"
	"testing"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

func TestBuildAlignsWithBuiltinTraex(t *testing.T) {
	d := Build(Options{Version: "1.2.3", CLIVersion: "traex 0.215.0"})
	if d.Family != runtimesdk.DriverFamilyTraex {
		t.Fatalf("family = %q", d.Family)
	}
	if d.Protocol != ProtocolCodexWire || string(d.Protocol) != "codex" {
		t.Fatalf("protocol = %q, want codex wire token", d.Protocol)
	}
	if d.DisplayName != "TRAE CLI" {
		t.Fatalf("display = %q", d.DisplayName)
	}
	if d.RefusesStartPermissionModes != true {
		t.Fatal("traex must refuse start permission modes")
	}
	if len(d.ChatPermissionModes) != 5 {
		t.Fatalf("chat modes = %d, want 5", len(d.ChatPermissionModes))
	}
	if len(d.EffortLevels) != 7 || d.AllowAutoEffort {
		t.Fatalf("efforts = %v auto=%v", d.EffortLevels, d.AllowAutoEffort)
	}
	if d.Uses == nil || !d.Uses.InteractiveSession || !d.Uses.ResumeSession || !d.Uses.HealthProbe {
		t.Fatalf("uses incomplete: %+v", d.Uses)
	}
	if d.Behaviors == nil || len(d.Behaviors.TranscriptKinds) != 1 ||
		d.Behaviors.TranscriptKinds[0] != runtimesdk.DriverTranscriptCodexRollout {
		t.Fatalf("behaviors = %+v", d.Behaviors)
	}
	if d.Package == nil || d.Package.Version != "traex 0.215.0" {
		t.Fatalf("package = %+v", d.Package)
	}
	if d.ExtID != ExtID {
		t.Fatalf("ext id = %q", d.ExtID)
	}
	// The descriptor must marshal the literal codex protocol token.
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["protocol"] != "codex" {
		t.Fatalf("wire protocol = %v", wire["protocol"])
	}
}

func TestBuildDefaultVersion(t *testing.T) {
	d := Build(Options{})
	if d.Package == nil || d.Package.Version != Version {
		t.Fatalf("package version = %+v", d.Package)
	}
}
