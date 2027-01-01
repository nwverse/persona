package schedule

import (
	"encoding/json"
	"testing"
)

// The fingerprint covers prompt, execution machine, cwd, source machine/conversation and space, but not the model or
// effort, and not runtime-assigned run session fields.
func TestOwnerConfigFingerprintDimensions(t *testing.T) {
	base := Task{Prompt: "prompt", ExecutionMachineID: "box", Cwd: "/wt", MachineID: "box",
		SessionID: "src", Space: "health", RunMachineID: "box", RunSessionID: "run-1"}
	fp := ownerConfigFingerprint(base)
	for _, mutate := range []func(*Task){
		func(x *Task) { x.Prompt = "changed" },
		func(x *Task) { x.ExecutionMachineID = "other" },
		func(x *Task) { x.Cwd = "/other" },
		func(x *Task) { x.MachineID = "other" },
		func(x *Task) { x.SessionID = "other" },
		func(x *Task) { x.Space = "docs" },
	} {
		changed := base
		mutate(&changed)
		if ownerConfigFingerprint(changed) == fp {
			t.Fatalf("fingerprint did not change for a covered dimension: %+v", changed)
		}
	}
	// Model/effort and the runtime run conversation are excluded.
	for _, mutate := range []func(*Task){
		func(x *Task) { x.Model = "m2" },
		func(x *Task) { x.Effort = "high" },
		func(x *Task) { x.Tier = "tier" },
		func(x *Task) { x.RunMachineID = "other" },
		func(x *Task) { x.RunSessionID = "run-2" },
	} {
		changed := base
		mutate(&changed)
		if ownerConfigFingerprint(changed) != fp {
			t.Fatalf("an excluded dimension changed the fingerprint: %+v", changed)
		}
	}
}

// A missing or mismatched fingerprint never trusts a task.
func TestOwnerConfigTrustedFailClosed(t *testing.T) {
	task := Task{Prompt: "p"}
	if ownerConfigTrusted(task) {
		t.Fatal("a task without a fingerprint was trusted")
	}
	task.OwnerConfigTrust = &OwnerConfigTrust{Fingerprint: "old"}
	if ownerConfigTrusted(task) {
		t.Fatal("a mismatched fingerprint was trusted")
	}
	task.OwnerConfigTrust.Fingerprint = ownerConfigFingerprint(task)
	if !ownerConfigTrusted(task) {
		t.Fatal("a matching fingerprint was not trusted")
	}
}

// Rollback compatibility (#51797): the new record carries only the fingerprint under the legacy start_grant key. An old
// binary decodes it into its StartGrant shape with an empty kind list, so it grants nothing.
func TestOwnerConfigTrustRollbackShape(t *testing.T) {
	type legacyStartGrant struct {
		Kinds     []string `json:"kinds"`
		Basis     string   `json:"basis"`
		GrantedAt string   `json:"granted_at"`
	}
	newRecord := `{"start_grant":{"config_fingerprint":"abc123"}}`
	var legacy struct {
		StartGrant *legacyStartGrant `json:"start_grant"`
	}
	if err := json.Unmarshal([]byte(newRecord), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.StartGrant == nil || len(legacy.StartGrant.Kinds) != 0 {
		t.Fatalf("a new fingerprint-only record must decode to no grant kinds on an old binary: %+v", legacy.StartGrant)
	}

	// An old kind-based grant decodes to an empty new fingerprint and is treated as no trust.
	oldRecord := `{"start_grant":{"kinds":["box|/wt|edit"],"basis":"old-basis","granted_at":"2026-12-31T00:00:00Z"}}`
	var modern struct {
		StartGrant *OwnerConfigTrust `json:"start_grant"`
	}
	if err := json.Unmarshal([]byte(oldRecord), &modern); err != nil {
		t.Fatal(err)
	}
	if modern.StartGrant == nil || modern.StartGrant.Fingerprint != "" {
		t.Fatalf("an old kind grant must yield no fingerprint: %+v", modern.StartGrant)
	}
	var task Task
	if err := json.Unmarshal([]byte(`{"prompt":"p","start_grant":{"config_fingerprint":"`+ownerConfigFingerprint(Task{Prompt: "p"})+`"}}`), &task); err != nil {
		t.Fatal(err)
	}
	if !ownerConfigTrusted(task) {
		t.Fatal("a new-shape fingerprint should trust")
	}
}
