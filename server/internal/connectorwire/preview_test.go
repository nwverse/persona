package connectorwire

import "testing"

func TestPreviewManifestBoundaries(t *testing.T) {
	p := WritePolicy{Action: "example_validate", InternalOnly: true, DryRunArg: "preview"}
	check := func(p WritePolicy) error { return CheckWritePolicies("example", []WritePolicy{p}, KeptVerb) }
	if err := check(p); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"send", "post", "pay", "delete", "merge", "reset_password", "rotateApiKey", "sendMessage"} {
		bad := p
		bad.Action = "example_" + name
		if check(bad) == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for _, field := range []string{"*", "nested.flag", "123", "UPPER", "x[]"} {
		bad := p
		bad.DryRunArg = field
		if check(bad) == nil {
			t.Errorf("accepted %q", field)
		}
	}
	p.InternalOnly = false
	if check(p) == nil {
		t.Fatal("external preview")
	}
	p.Ledger, p.ResourceArg, p.Reversible = LedgerRulebook, "book", true
	if !p.EffectiveInternalOnly() || check(p) != nil {
		t.Fatal("ledger must be internal")
	}
	m := Manifest{WritePolicies: []WritePolicy{p}, ConfirmAlways: []string{"example_*"}}
	if m.InternalAction(p.Action) {
		t.Fatal("always-confirm action")
	}
	m.ConfirmAlways = nil
	m.VisibleWrites = []VisibleWritePolicy{{Action: p.Action, Audience: VisibleWriteAudienceHumanExternal}}
	if m.InternalAction(p.Action) {
		t.Fatal("external audience")
	}
}
