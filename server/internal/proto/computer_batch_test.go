package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func validBatch() ControlBatch {
	return ControlBatch{
		ApprovalRevision: 3,
		LeaseEpoch:       5,
		TreeRevision:     9,
		TotalTimeoutMS:   30000,
		Steps: []ControlBatchStep{
			{Kind: ControlBatchKindFind, ID: "save", Query: "Save", Role: "AXButton", TimeoutMS: 2000},
			{Kind: ControlBatchKindAct, Action: &PersonaControlAction{Op: "click", Ref: "$save"}},
			{Kind: ControlBatchKindWait, Condition: "element_exists", Ref: "e:1:0:AXButton", TimeoutMS: 2000},
			{Kind: ControlBatchKindAssert, Assertion: "title_contains", Expected: "Save", Ref: "e:1:0:AXButton"},
			{Kind: ControlBatchKindRecover, TimeoutMS: 1000, Fallback: &ControlBatchStep{Kind: ControlBatchKindAct, Action: &PersonaControlAction{Op: "press", Key: "escape"}}},
		},
	}
}

func TestControlBatchValidateAcceptsTypedSteps(t *testing.T) {
	if err := validBatch().Validate(); err != nil {
		t.Fatalf("valid batch rejected: %v", err)
	}
}

func TestControlBatchValidateRejectsStatically(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ControlBatch)
		want   string
	}{
		{"no approval revision", func(b *ControlBatch) { b.ApprovalRevision = 0 }, "approval_revision"},
		{"no lease epoch", func(b *ControlBatch) { b.LeaseEpoch = 0 }, "lease_epoch"},
		{"no tree revision", func(b *ControlBatch) { b.TreeRevision = 0 }, "tree_revision"},
		{"no total timeout", func(b *ControlBatch) { b.TotalTimeoutMS = 0 }, "total_timeout_ms"},
		{"total timeout over cap", func(b *ControlBatch) { b.TotalTimeoutMS = ControlBatchMaxTotalTimeoutMS + 1 }, "total_timeout_ms"},
		{"no steps", func(b *ControlBatch) { b.Steps = nil }, "steps count"},
		{"too many steps", func(b *ControlBatch) {
			b.Steps = make([]ControlBatchStep, ControlBatchMaxSteps+1)
			for i := range b.Steps {
				b.Steps[i] = ControlBatchStep{Kind: ControlBatchKindFind, Ref: "e1"}
			}
		}, "steps count"},
		{"step timeout over cap", func(b *ControlBatch) { b.Steps[0].TimeoutMS = ControlBatchMaxStepTimeoutMS + 1 }, "timeout_ms"},
		{"sum of step timeouts over total", func(b *ControlBatch) {
			b.TotalTimeoutMS = 1000
			b.Steps[0].TimeoutMS = 1000
			b.Steps[2].TimeoutMS = 1000
		}, "exceeds total_timeout_ms"},
		{"unknown step kind", func(b *ControlBatch) { b.Steps[0].Kind = "script" }, "unknown kind"},
		{"find missing target", func(b *ControlBatch) { b.Steps[0].Query, b.Steps[0].Role = "", "" }, "find requires"},
		{"act missing action", func(b *ControlBatch) { b.Steps[1].Action = nil }, "act requires action"},
		{"act unknown op", func(b *ControlBatch) { b.Steps[1].Action.Op = "key_down" }, "unsupported action op"},
		{"act click missing target", func(b *ControlBatch) { b.Steps[1].Action.Ref = "" }, "requires ref or x and y"},
		{"act fill missing ref", func(b *ControlBatch) {
			b.Steps[1].Action = &PersonaControlAction{Op: "fill", Text: "hello"}
		}, "fill requires ref"},
		{"act press missing key", func(b *ControlBatch) {
			b.Steps[1].Action = &PersonaControlAction{Op: "press"}
		}, "press requires key"},
		{"act scroll missing direction", func(b *ControlBatch) {
			b.Steps[1].Action = &PersonaControlAction{Op: "scroll", Amount: 2}
		}, "scroll requires direction"},
		{"act scroll bad amount", func(b *ControlBatch) {
			b.Steps[1].Action = &PersonaControlAction{Op: "scroll", Direction: "down", Amount: 0}
		}, "scroll requires amount"},
		{"wait missing timeout", func(b *ControlBatch) { b.Steps[2].TimeoutMS = 0 }, "wait requires timeout_ms"},
		{"wait unknown condition", func(b *ControlBatch) { b.Steps[2].Condition = "forever" }, "unknown wait condition"},
		{"wait missing target", func(b *ControlBatch) { b.Steps[2].Ref = "" }, "wait element_exists requires"},
		{"assert unknown assertion", func(b *ControlBatch) { b.Steps[3].Assertion = "looks_nice" }, "unknown assert assertion"},
		{"assert missing expected", func(b *ControlBatch) { b.Steps[3].Expected = "" }, "requires expected"},
		{"recover first", func(b *ControlBatch) { b.Steps = []ControlBatchStep{b.Steps[4]} }, "recover must follow"},
		{"recover missing fallback", func(b *ControlBatch) { b.Steps[4].Fallback = nil }, "recover requires fallback"},
		{"recover nested recover", func(b *ControlBatch) {
			b.Steps[4].Fallback = &ControlBatchStep{Kind: ControlBatchKindRecover, TimeoutMS: 1000,
				Fallback: &ControlBatchStep{Kind: ControlBatchKindFind, Ref: "e1"}}
		}, "cannot nest"},
		{"recover missing timeout", func(b *ControlBatch) { b.Steps[4].TimeoutMS = 0 }, "recover requires timeout_ms"},
		{"duplicate id", func(b *ControlBatch) {
			b.Steps[2].ID = "save"
		}, "duplicate id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := validBatch()
			tc.mutate(&b)
			err := b.Validate()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestControlBatchCandidateGovernance(t *testing.T) {
	batch := validBatch()
	isProtected := func(app string) bool { return app == "System Settings" || app == "com.apple.systempreferences" }

	c := NewControlBatchCandidate(batch, "TextEdit", "trace-1")
	if !c.ReadOnly || !c.Redacted || c.Approval != ControlBatchApprovalNone {
		t.Fatalf("candidate defaults = %+v", c)
	}
	if err := c.Validate(isProtected); err != nil {
		t.Fatalf("clean candidate rejected: %v", err)
	}
	if err := c.ValidateForPromotion(isProtected); err == nil {
		t.Fatal("unapproved candidate passed promotion validation")
	}
	if _, err := c.Promote("", 1, isProtected); err == nil {
		t.Fatal("empty approver promoted candidate")
	}
	if _, err := c.Promote("owner", 0, isProtected); err == nil {
		t.Fatal("zero approval revision promoted candidate")
	}
	promoted, err := c.Promote("owner", 7, isProtected)
	if err != nil {
		t.Fatalf("explicit promotion failed: %v", err)
	}
	if promoted.Approval != ControlBatchApprovalApproved || promoted.OwnerApprovalRevision != 7 || promoted.ApprovedBy != "owner" {
		t.Fatalf("promoted candidate = %+v", promoted)
	}
	if err := promoted.ValidateForPromotion(isProtected); err != nil {
		t.Fatalf("promoted candidate failed validation: %v", err)
	}

	// Protected apps can never be candidate targets.
	protected := NewControlBatchCandidate(batch, "System Settings", "trace-2")
	if err := protected.Validate(isProtected); err == nil || !strings.Contains(err.Error(), "protected app") {
		t.Fatalf("protected candidate = %v", err)
	}
	// Read-only and redaction are mandatory.
	notReadOnly := c
	notReadOnly.ReadOnly = false
	if err := notReadOnly.Validate(isProtected); err == nil {
		t.Fatal("mutable candidate accepted")
	}
	notRedacted := c
	notRedacted.Redacted = false
	if err := notRedacted.Validate(isProtected); err == nil {
		t.Fatal("unredacted candidate accepted")
	}
	// Raw secret/credential text in a fill action is rejected.
	secretBatch := validBatch()
	secretBatch.Steps[1].Action = &PersonaControlAction{Op: "fill", Ref: "e-password", Text: "hunter2"}
	secretCandidate := NewControlBatchCandidate(secretBatch, "TextEdit", "trace-3")
	if err := secretCandidate.Validate(isProtected); err == nil || !strings.Contains(err.Error(), "raw secret") {
		t.Fatalf("secret candidate = %v", err)
	}
	// Credential-like tokens in non-fill fields are rejected too.
	credBatch := validBatch()
	credBatch.Steps[0].Query = "Bearer abc123"
	credCandidate := NewControlBatchCandidate(credBatch, "TextEdit", "trace-4")
	if err := credCandidate.Validate(isProtected); err == nil || !strings.Contains(err.Error(), "credential-like") {
		t.Fatalf("credential candidate = %v", err)
	}
	// An approved candidate still cannot bypass protected-app/redaction checks.
	approvedProtected := promoted
	approvedProtected.TargetApp = "com.apple.systempreferences"
	if err := approvedProtected.ValidateForPromotion(isProtected); err == nil {
		t.Fatal("approved protected candidate passed")
	}
}

func TestControlBatchFillModesValidate(t *testing.T) {
	base := validBatch()
	for _, mode := range []ControlFillMode{"", ControlFillModeTypeText, ControlFillModeSetValue, ControlFillModeSecret} {
		b := base
		b.Steps[1].Action = &PersonaControlAction{Op: "fill", Ref: "e:1", FillMode: mode}
		if err := b.Validate(); err != nil {
			t.Fatalf("fill_mode %q rejected: %v", mode, err)
		}
	}
	bad := base
	bad.Steps[1].Action = &PersonaControlAction{Op: "fill", Ref: "e:1", FillMode: "replace"}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "unsupported fill_mode") {
		t.Fatalf("unknown fill_mode = %v", err)
	}
	secretText := base
	secretText.Steps[1].Action = &PersonaControlAction{Op: "fill", Ref: "e:1", FillMode: ControlFillModeSecret, Text: "raw"}
	if err := secretText.Validate(); err == nil || !strings.Contains(err.Error(), "raw text") {
		t.Fatalf("secret fill with text = %v", err)
	}
}

func TestControlBatchWirePreservesExplicitZeroCoordinates(t *testing.T) {
	raw := `{"approval_revision":1,"lease_epoch":1,"tree_revision":1,"total_timeout_ms":1000,"steps":[` +
		`{"kind":"act","action":{"op":"click","x":0,"y":0}},` +
		`{"kind":"act","action":{"op":"click","x":0,"y":40}},` +
		`{"kind":"act","action":{"op":"focus","x":30,"y":0}}]}`
	var batch ControlBatch
	if err := json.Unmarshal([]byte(raw), &batch); err != nil {
		t.Fatalf("unmarshal explicit zero coordinates: %v", err)
	}
	if err := batch.Validate(); err != nil {
		t.Fatalf("explicit zero coordinates rejected: %v", err)
	}
	for i, step := range batch.Steps {
		if step.Action == nil || !step.Action.HasCoordinates() {
			t.Fatalf("step %d lost explicit coordinates: %+v", i, step.Action)
		}
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal explicit zero coordinates: %v", err)
	}
	for _, want := range []string{`"x":0,"y":0`, `"x":0,"y":40`, `"x":30,"y":0`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("encoded batch %s does not contain %s", encoded, want)
		}
	}
	var decoded ControlBatch
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("roundtrip unmarshal: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("roundtrip batch rejected: %v", err)
	}
	if decoded.Steps[0].Action == nil || decoded.Steps[0].Action.X != 0 || decoded.Steps[0].Action.Y != 0 ||
		decoded.Steps[1].Action == nil || decoded.Steps[1].Action.X != 0 || decoded.Steps[1].Action.Y != 40 ||
		decoded.Steps[2].Action == nil || decoded.Steps[2].Action.X != 30 || decoded.Steps[2].Action.Y != 0 {
		t.Fatalf("roundtrip coordinates = %+v", decoded.Steps)
	}

	// A partial coordinate pair stays invalid on the wire, and actions without coordinates emit neither key.
	var partial ControlBatch
	if err := json.Unmarshal([]byte(`{"approval_revision":1,"lease_epoch":1,"tree_revision":1,"total_timeout_ms":1000,"steps":[`+
		`{"kind":"act","action":{"op":"click","x":0}}]}`), &partial); err != nil {
		t.Fatalf("unmarshal partial coordinates: %v", err)
	}
	if err := partial.Validate(); err == nil || !strings.Contains(err.Error(), "requires ref or x and y") {
		t.Fatalf("partial zero coordinate pair accepted: %v", err)
	}
	plain, err := json.Marshal(validBatch())
	if err != nil {
		t.Fatalf("marshal batch without coordinates: %v", err)
	}
	if strings.Contains(string(plain), `"x":`) || strings.Contains(string(plain), `"y":`) {
		t.Fatalf("batch without coordinates serialized coordinate keys: %s", plain)
	}
}
