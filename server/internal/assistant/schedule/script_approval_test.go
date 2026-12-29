package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func reviewedScriptScope() scriptScope {
	return scriptScope{Manager: "manager", TaskID: "task", Definition: "daily-0900", Generation: 1, Owner: "slot", Consumer: "metrics", Program: proto.ScheduledScript{MachineID: "node", Interpreter: "/bin/sh", Directory: "/work", Source: "printf test", Args: []string{"value"}, TimeoutSeconds: 10, Output: proto.ScriptJSON}}
}

func TestScriptRequiresDirectInTimeApprovalOfThisCard(t *testing.T) {
	now := time.Unix(1000, 0)
	c, ok := prepareScriptReview(reviewedScriptScope(), "review", now.Add(time.Minute))
	if !ok {
		t.Fatal("valid proposal rejected")
	}
	yes, no := true, false
	for _, r := range []proto.Resolution{
		{}, {Allow: &no}, {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, {Allow: &yes, Remembered: true},
		{Allow: &yes, Pending: true}, {Allow: &yes, Cancel: true}, {Allow: &yes, Late: true}, {Allow: &yes, Dismiss: true},
		{Allow: &yes, EditedText: "different"}, {Allow: &yes, Always: true}, {Allow: &yes, ApprovalID: "old"},
	} {
		if _, ok := c.approve("review", r, now); ok {
			t.Fatal("accepted a non-owner or stale answer")
		}
	}
	r := proto.Resolution{Allow: &yes}
	if _, ok := c.approve("other", r, now); ok {
		t.Fatal("accepted another card")
	}
	if _, ok := c.approve("review", r, c.expires); ok {
		t.Fatal("accepted an expired card")
	}
	if _, ok := c.approve("review", r, now); !ok {
		t.Fatal("owner decision rejected")
	}
}

func TestScriptGrantBindsEveryExecutionInput(t *testing.T) {
	now := time.Unix(1000, 0)
	c, _ := prepareScriptReview(reviewedScriptScope(), "review", now.Add(time.Minute))
	yes := true
	grant, ok := c.approve("review", proto.Resolution{Allow: &yes}, now)
	if !ok {
		t.Fatal("owner decision rejected")
	}
	scope := reviewedScriptScope()
	program, ok := grant.program(scope, "node", true, false)
	if !ok {
		t.Fatal("reviewed execution rejected")
	}
	scope.Program.Args[0] = "replacement"
	if program.Args[0] != "value" {
		t.Fatal("dispatch shares mutable arguments")
	}
	for name, mutate := range map[string]func(*scriptScope){
		"manager":     func(s *scriptScope) { s.Manager = "other" },
		"task":        func(s *scriptScope) { s.TaskID = "other" },
		"cadence":     func(s *scriptScope) { s.Definition = "hourly" },
		"owner":       func(s *scriptScope) { s.Owner = "other" },
		"generation":  func(s *scriptScope) { s.Generation++ },
		"consumer":    func(s *scriptScope) { s.Consumer = "other" },
		"trigger":     func(s *scriptScope) { s.AllowManual = true },
		"manifest":    func(s *scriptScope) { s.Manifest = "version: v1" },
		"target":      func(s *scriptScope) { s.Program.MachineID = "other" },
		"interpreter": func(s *scriptScope) { s.Program.Interpreter = "/bin/other" },
		"directory":   func(s *scriptScope) { s.Program.Directory = "/other" },
		"source":      func(s *scriptScope) { s.Program.Source += " " },
		"args":        func(s *scriptScope) { s.Program.Args[0] = "new" },
		"timeout":     func(s *scriptScope) { s.Program.TimeoutSeconds++ },
		"output":      func(s *scriptScope) { s.Program.Output = proto.ScriptExitOnly; s.Owner = ""; s.Consumer = "" },
	} {
		s := reviewedScriptScope()
		mutate(&s)
		if _, ok := grant.program(s, string(s.Program.MachineID), true, false); ok {
			t.Errorf("grant crossed a change to %s", name)
		}
	}
	for _, tc := range []struct {
		machine         string
		capable, manual bool
	}{{"other", true, false}, {"node", false, false}, {"node", true, true}} {
		if _, ok := grant.program(reviewedScriptScope(), tc.machine, tc.capable, tc.manual); ok {
			t.Fatal("changed target or unapproved trigger")
		}
	}
}

func TestScriptArtifactRequiresOneCompleteVersionedObject(t *testing.T) {
	code := 0
	good := proto.ScheduledScriptResult{Completed: true, ExitCode: &code, Stdout: []byte(`{"version":1,"payload":{"value":2}}`)}
	payload, err := scriptArtifact(proto.ScriptJSON, good)
	if err != nil || string(payload) != `{"value":2}` {
		t.Fatalf("unexpected artifact: %v", err)
	}
	for _, input := range []string{
		"", `{}`, `{"version":1,"version":1,"payload":{"value":2}}`,
		`{"version":1,"payload":{"value":2,"value":3}}`,
		`{"Version":1,"payload":{"value":2}}`, `{"version":1,"payload":{"value":2},"extra":true}`,
		`{"version":1,"payload":{"value":1e999}}`, `{"version":2,"payload":{"value":2}}`,
		`{"version":1,"payload":[]}`, string(good.Stdout) + " {}", string([]byte{0xff}),
	} {
		r := good
		r.Stdout = []byte(input)
		if _, err := scriptArtifact(proto.ScriptJSON, r); err == nil {
			t.Errorf("accepted invalid envelope %q", input)
		}
	}
	bad := 1
	for _, r := range []proto.ScheduledScriptResult{
		{}, {Completed: true}, {Completed: true, ExitCode: &bad, Stdout: good.Stdout}, {Completed: true, ExitCode: &code, Overflow: true, Stdout: good.Stdout},
		{Completed: true, ExitCode: &code, Stdout: make([]byte, proto.ScriptOutputLimit+1)},
	} {
		if _, err := scriptArtifact(proto.ScriptJSON, r); err == nil {
			t.Fatal("accepted ambiguous or failed output")
		}
	}
	if _, err := scriptArtifact(proto.ScriptExitOnly, proto.ScheduledScriptResult{Completed: true}); err == nil {
		t.Fatal("missing exit status")
	}
	if _, err := scriptArtifact(proto.ScriptExitOnly, proto.ScheduledScriptResult{Completed: true, ExitCode: &code}); err != nil {
		t.Fatal(err)
	}
}

// TestScriptEmptyManifestPreservesLegacyReviewBytesAndDigest pins the exact
// JSON serialization and SHA-256 digest when Manifest is empty so existing
// grants without a manifest keep matching across upgrades, and verifies that a
// single-byte Manifest edit invalidates an approved manifest grant.
func TestScriptEmptyManifestPreservesLegacyReviewBytesAndDigest(t *testing.T) {
	now := time.Unix(1000, 0)
	scope := reviewedScriptScope()
	challenge, ok := prepareScriptReview(scope, "review", now.Add(time.Minute))
	if !ok {
		t.Fatal("valid legacy scope rejected")
	}
	const wantReview = `{"Manager":"manager","TaskID":"task","Definition":"daily-0900","Generation":1,"Owner":"slot","Consumer":"metrics","AllowManual":false,"Program":{"machine_id":"node","interpreter":"/bin/sh","source":"printf test","args":["value"],"directory":"/work","timeout_seconds":10,"output":"json_v1"}}`
	if string(challenge.review) != wantReview {
		t.Fatalf("empty-manifest review bytes drifted:\ngot:  %s\nwant: %s", challenge.review, wantReview)
	}
	yes := true
	legacyGrant, ok := challenge.approve("review", proto.Resolution{Allow: &yes}, now)
	if !ok {
		t.Fatal("approve legacy scope")
	}
	if !legacyGrant.matches(scope) {
		t.Fatal("legacy grant did not match empty-manifest scope")
	}

	// Non-empty manifest: any single-character edit invalidates the grant.
	withManifest := reviewedScriptScope()
	withManifest.Manifest = "Version: v1\nCadence: 60m\n"
	c2, ok := prepareScriptReview(withManifest, "review-2", now.Add(time.Minute))
	if !ok {
		t.Fatal("manifest scope rejected")
	}
	manifestGrant, ok := c2.approve("review-2", proto.Resolution{Allow: &yes}, now)
	if !ok {
		t.Fatal("approve manifest scope")
	}
	if !manifestGrant.matches(withManifest) {
		t.Fatal("manifest grant did not match identical manifest")
	}
	edited := withManifest
	edited.Manifest = "Version: v2\nCadence: 60m\n"
	if manifestGrant.matches(edited) {
		t.Fatal("single-character manifest edit still matched previous grant")
	}
	if manifestGrant.matches(scope) {
		t.Fatal("clearing manifest still matched previous manifest grant")
	}

	// Overlong or NUL-containing manifests fail validation closed.
	tooLong := reviewedScriptScope()
	tooLong.Manifest = string(make([]byte, proto.ScriptManifestLimit+1))
	if _, ok := prepareScriptReview(tooLong, "review-3", now.Add(time.Minute)); ok {
		t.Fatal("accepted oversized manifest")
	}
	withNUL := reviewedScriptScope()
	withNUL.Manifest = "bad\x00manifest"
	if _, ok := prepareScriptReview(withNUL, "review-4", now.Add(time.Minute)); ok {
		t.Fatal("accepted NUL byte in manifest")
	}
}
