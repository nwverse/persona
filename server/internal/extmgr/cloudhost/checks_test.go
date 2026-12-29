package cloudhost

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// A refused answer is logged by its definition and path, never by the value the validator found there.
func TestCloudSchemaRuleSaysNoValue(t *testing.T) {
	raw := []byte(`{"account": "acct", "id": "i-1", "state": "rebooting 203.0.113.7", "secret 198.51.100.1": 1}`)
	err := wire.ValidateJSON("CloudInstance", raw)
	if err == nil {
		t.Fatal("the answer passed")
	}
	rule := SchemaRule("CloudInstance", err)
	if !strings.HasPrefix(rule, "does not match CloudInstance") || strings.Contains(rule, "203.0.113") || strings.Contains(rule, "198.51.100") ||
		strings.Contains(rule, "rebooting") || strings.Contains(rule, "secret") {
		t.Fatalf("rule %q (from %v)", rule, err)
	}
	if rule := SchemaRule("CloudInstance", errors.New("203.0.113.7")); rule != "does not match CloudInstance" {
		t.Fatalf("another error's rule %q", rule)
	}
}

// A provider's answer as the hub passes it on: one line of text, plain addresses once, an https link without
// credentials, the standard actions once and only the custom actions the manifest declares.
func TestCheckInstance(t *testing.T) {
	in := wire.CloudInstance{DisplayName: "Spot\nbox", PublicIps: []string{"203.0.113.10", "not-an-ip", "fe80::1%eth0", "203.0.113.10"},
		ConsoleURL: "https://user:secret@console.example.com/i", Spec: &wire.CloudSpec{Size: "a\tb"},
		Actions:       []wire.CloudActionKind{"start", "custom", "start", "console"},
		CustomActions: []wire.CloudCustomActionID{"renew", "undeclared", "renew"}}
	out := CheckInstance([]wire.CloudCustomAction{{ID: "renew"}}, in)
	if out.DisplayName != "Spot box" || len(out.PublicIps) != 1 || out.ConsoleURL != "" || out.Spec.Size != "a b" || in.Spec.Size != "a\tb" ||
		len(out.Actions) != 2 || len(out.CustomActions) != 1 {
		t.Fatalf("checked %+v", out)
	}
	if got := Line("ok \u202edias\u202c zero\u200bwidth\ufeff\tend", 80); got != "ok dias zerowidth end" {
		t.Fatalf("a line with unseen format characters %q", got)
	}
	if got := CheckInstance(nil, wire.CloudInstance{Billing: "Billed\nper second"}).Billing; got != "Billed per second" {
		t.Fatalf("billing %q", got)
	}
	if Link("http://example.com") || Link("https://example.com/\x00") || !Link("https://example.com/x?t=1") {
		t.Fatal("links")
	}
}
