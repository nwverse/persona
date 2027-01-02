package cloudanswer

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSetUp(t *testing.T) {
	for name, c := range map[string]struct {
		contributes map[string]json.RawMessage
		want        bool
	}{
		"named":                {map[string]json.RawMessage{"cloud_hosts": json.RawMessage(`[{"id": "other"}, {"id": "main"}]`)}, true},
		"not named":            {map[string]json.RawMessage{"cloud_hosts": json.RawMessage(`[{"id": "other"}]`)}, false},
		"none set up":          {map[string]json.RawMessage{"cloud_hosts": json.RawMessage(`[]`)}, false},
		"says nothing of them": {map[string]json.RawMessage{"ui": json.RawMessage(`[]`)}, true},
		"not answered yet":     {nil, true},
		"unreadable":           {map[string]json.RawMessage{"cloud_hosts": json.RawMessage(`"all"`)}, true},
	} {
		if got := SetUp(c.contributes, "main"); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestAddressesAndLinks(t *testing.T) {
	if got := IPs([]string{"203.0.113.10", "not-an-ip", "fe80::1%eth0", " 203.0.113.10 ", "2001:db8::1"}); !slices.Equal(got, []string{"203.0.113.10", "2001:db8::1"}) {
		t.Errorf("addresses %v", got)
	}
	for link, want := range map[string]bool{"https://console.example.com/x": true, "http://console.example.com": false, "https://user:secret@console.example.com": false, "https://": false, "": false, "https://a.example.com/\n": false} {
		if got := Link(link); got != want {
			t.Errorf("link %q: %v, want %v", link, got, want)
		}
	}
}

// A refused answer is logged by its definition and path, never by the value the validator found there.
func TestLine(t *testing.T) {
	if got := Line("  The key\n was\x07 refused.  ", 100); got != "The key was refused." {
		t.Errorf("line %q", got)
	}
	if got := Line("", 10); got != "" {
		t.Errorf("empty %q", got)
	}
	if got := Line(strings.Repeat("a", 50), 10); len([]rune(got)) > 11 {
		t.Errorf("not clipped: %q", got)
	}
}

func TestSchemaRuleSaysNoValue(t *testing.T) {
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
