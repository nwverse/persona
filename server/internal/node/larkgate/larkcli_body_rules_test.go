package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A body-scoped rule on `lark-cli api` fails closed when the gate cannot read the body the CLI would send (#25899).
func TestLarkCLIBodyScopedRules(t *testing.T) {
	needsLarkGate(t)
	const route = "/open-apis/drive/v1/permissions/doc1/members"
	rule := func(action string, body map[string]any) proto.LarkRule {
		return proto.LarkRule{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: body, Action: action}
	}
	full := map[string]any{"perm": "full_access"}
	denyOnly := []proto.LarkRule{rule("deny", full)}
	denyThenAllow := []proto.LarkRule{rule("deny", full), rule("allow", nil)}
	for _, tc := range []struct {
		name  string
		flags []string // after the method and path, unless they name their own
		// want is the decision with only the deny rule, then with an allow for the rest of the route after it.
		want, wantAllow string
	}{
		{"exact", []string{"--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"inline flag", []string{`--data={"perm":"full_access"}`}, "deny", "deny"},
		{"case variant", []string{"--data", `{"PERM":"full_access"}`}, "deny", "deny"},
		{"duplicate key", []string{"--data", `{"perm":"view","perm":"full_access"}`}, "deny", "deny"},
		{"malformed", []string{"--data", "not-json"}, "deny", "deny"},
		{"not an object", []string{"--data", `[{"perm":"full_access"}]`}, "deny", "deny"},
		{"quotes the CLI strips", []string{"--data", `'{"perm":"full_access"}'`}, "deny", "deny"},
		{"file", []string{"--data", "@body.json"}, "deny", "deny"},
		{"stdin", []string{"--data", "-"}, "deny", "deny"},
		{"after the json switch", []string{"--json", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"last value wins after the json switch", []string{"--data", `{"perm":"view"}`, "--json", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"json as another flag's value", []string{"--data", `{"perm":"view"}`, "--output", "--json", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"after a flag of unknown arity", []string{"--future", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"method and path after --", []string{"api", "--data", `{"perm":"full_access"}`, "--", "POST", route}, "deny", "deny"},
		{"path after --", []string{"api", "POST", "--data", `{"perm":"full_access"}`, "--", route}, "deny", "deny"},
		{"-- as a flag's value before the one that ends the flags", []string{"api", "-o", "--", "--data", `{"perm":"full_access"}`, "--", "POST", route}, "deny", "deny"},
		{"allowed, -- as a flag's value", []string{"-o", "--", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"unreadable body before --", []string{"api", "--data", "not-json", "--", "POST", route}, "deny", "deny"},
		// lark-cli refuses more than two arguments; the gate does not count on it.
		{"data flag after --", []string{"api", "--data", `{"perm":"view"}`, "--", "POST", route, "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"only data flag after --", []string{"--", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"attached jq", []string{"-q.", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"attached output", []string{"-o/tmp/out", "--data", `{"PERM":"full_access"}`}, "deny", "deny"},
		{"attached value of an unknown flag", []string{"-z.", "--data", `{"perm":"view"}`}, "deny", "deny"},
		{"attached value in a cluster", []string{"-zq.", "--data", `{"perm":"view"}`}, "deny", "deny"},
		{"allowed after attached jq", []string{"-q.", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed after attached output", []string{"-o/tmp/out", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed, method and path after --", []string{"api", "--data", `{"perm":"view"}`, "--", "POST", route}, "confirm", "allow"},
		{"allowed, path after --", []string{"api", "POST", "--data", `{"perm":"view"}`, "--", route}, "confirm", "allow"},
		{"allowed, trailing --", []string{"--data", `{"perm":"view"}`, "--"}, "confirm", "allow"},
		{"allowed", []string{"--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed after the json switch", []string{"--json", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed before the json switch", []string{"--data", `{"perm":"view"}`, "--json", "--as", "user"}, "confirm", "allow"},
		{"no body", nil, "confirm", "allow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.flags
			if len(args) == 0 || args[0] != "api" {
				args = append([]string{"api", "POST", route}, args...)
			}
			for _, actual := range []bool{false, true} { // the static gate's argv, then the runtime shim's
				c, reason, ok := ParseLarkCLIArgs(args, nil, false, actual)
				if !ok || reason != "" {
					t.Fatalf("actual=%v: not parsed: %q", actual, reason)
				}
				if got := larkDecision(proto.AssistantLark{Rules: denyOnly}, c); got != tc.want {
					t.Errorf("actual=%v, deny rule: got %s, want %s", actual, got, tc.want)
				}
				if got := larkDecision(proto.AssistantLark{Rules: denyThenAllow}, c); got != tc.wantAllow {
					t.Errorf("actual=%v, deny then allow: got %s, want %s", actual, got, tc.wantAllow)
				}
			}
		})
	}

	// An unreadable body changes nothing where no body-scoped rule could apply to it.
	for name, tc := range map[string]struct {
		rules []proto.LarkRule
		want  string
	}{
		"no rules":              {nil, "confirm"},
		"allow for the route":   {[]proto.LarkRule{rule("allow", nil)}, "allow"},
		"allow before the deny": {[]proto.LarkRule{rule("allow", nil), rule("deny", full)}, "allow"},
		"deny on another route": {[]proto.LarkRule{{Method: "POST", Path: "/open-apis/im/**", Body: full, Action: "deny"}}, "confirm"},
	} {
		c, _, ok := ParseLarkCLIArgs([]string{"api", "POST", route, "--data", "not-json"}, nil, false, true)
		if got := larkDecision(proto.AssistantLark{Rules: tc.rules}, c); !ok || got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

func TestLarkCLIAPIArguments(t *testing.T) {
	needsLarkGate(t)
	for _, tc := range []struct {
		args  []string
		query string
	}{
		{[]string{"api", "GET", "/open-apis/x", "--json", "--params", `{"a":"1"}`}, `{"a":"1"}`},
		{[]string{"api", "GET", "/open-apis/x", "--params", `{"a":"1"}`, "--json", "--as", "user"}, `{"a":"1"}`},
		{[]string{"api", "GET", "-q.", "--params", `{"a":"1"}`, "--", "/open-apis/x"}, `{"a":"1"}`},
	} {
		if c, _, ok := ParseLarkCLIArgs(tc.args, nil, false, true); !ok || c.Method != "GET" || c.Path != "/open-apis/x" || c.Query != tc.query {
			t.Errorf("%q: ok %v, %s %s, query %q", tc.args, ok, c.Method, c.Path, c.Query)
		}
	}
	// Shell text after -- may still expand to anything; the runtime's own argv is literal.
	for _, args := range [][]string{{"api", "--", "POST", "/open-apis/$X"}, {"api", "POST", "--", "$X"}} {
		if c, _, ok := ParseLarkCLIArgs(args, nil, false, false); ok {
			t.Errorf("%q: the static gate took it for %s %s", args, c.Method, c.Path)
		}
	}
	if c, _, ok := ParseLarkCLIArgs([]string{"api", "--", "POST", "/open-apis/$X"}, nil, false, true); !ok || c.Path != "/open-apis/$X" {
		t.Errorf("runtime argv: ok %v, path %q", ok, c.Path)
	}
}
