package larkgate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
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
		{"attached value in a cluster", []string{"-hq.", "--help=false", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"allowed after attached jq", []string{"-q.", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed after attached output", []string{"-o/tmp/out", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed, method and path after --", []string{"api", "--data", `{"perm":"view"}`, "--", "POST", route}, "confirm", "allow"},
		{"allowed, path after --", []string{"api", "POST", "--data", `{"perm":"view"}`, "--", route}, "confirm", "allow"},
		{"allowed, trailing --", []string{"--data", `{"perm":"view"}`, "--"}, "confirm", "allow"},
		{"allowed", []string{"--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed after the json switch", []string{"--json", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"allowed before the json switch", []string{"--data", `{"perm":"view"}`, "--json", "--as", "user"}, "confirm", "allow"},
		{"data token as output value", []string{"--output", "--data"}, "confirm", "allow"},
		{"data token as short output value", []string{"-o", "--data"}, "confirm", "allow"},
		{"inline data token as output value", []string{"--output", `--data={"perm":"full_access"}`}, "confirm", "allow"},
		{"inline output flag with data value", []string{"--output=--data"}, "confirm", "allow"},
		{"attached short output value containing data", []string{"-o--data"}, "confirm", "allow"},
		{"data token as output value before allowed data", []string{"--output", "--data", "--data", `{"perm":"view"}`}, "confirm", "allow"},
		{"data token as output value before denied data", []string{"--output", "--data", "--data", `{"perm":"full_access"}`}, "deny", "deny"},
		{"missing data value", []string{"--data"}, "deny", "deny"},
		{"empty data value", []string{"--data", ""}, "deny", "deny"},
		{"inline empty data value", []string{"--data="}, "deny", "deny"},
		{"whitespace data value", []string{"--data", "   "}, "deny", "deny"},
		{"data token as output value then missing real data", []string{"--output", "--data", "--data"}, "deny", "deny"},
		{"allowed data then missing second data", []string{"--data", `{"perm":"view"}`, "--data"}, "deny", "deny"},
		{"allowed data then empty second data", []string{"--data", `{"perm":"view"}`, "--data", ""}, "deny", "deny"},
		{"unknown flag before output --data stays opaque", []string{"--future", "--output", "--data"}, "deny", "deny"},
		{"unknown flag before inline data stays opaque", []string{"--future", `--data={"perm":"full_access"}`}, "deny", "deny"},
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

func TestLarkCLIOpaqueBodyFlagArity(t *testing.T) {
	needsLarkGate(t)
	const route = "/open-apis/drive/v1/permissions/doc1/members"
	for _, tc := range []struct {
		name       string
		flags      []string
		wantBody   string
		wantOpaque bool
	}{
		{"output consumes --data", []string{"--output", "--data"}, "", false},
		{"short -o consumes --data", []string{"-o", "--data"}, "", false},
		{"output consumes inline --data=", []string{"--output", `--data={"perm":"full_access"}`}, "", false},
		{"output inline --data", []string{"--output=--data"}, "", false},
		{"attached -o--data", []string{"-o--data"}, "", false},
		{"output consumes --data then real --data", []string{"--output", "--data", "--data", `{"perm":"view"}`}, `{"perm":"view"}`, false},
		{"missing --data value", []string{"--data"}, "", true},
		{"empty --data value", []string{"--data", ""}, "", true},
		{"inline empty --data=", []string{"--data="}, "", true},
		{"whitespace --data value", []string{"--data", "   "}, "   ", true},
		{"output consumes --data then missing --data", []string{"--output", "--data", "--data"}, "", true},
		{"unknown flag before --output --data", []string{"--future", "--output", "--data"}, "", true},
		{"unknown flag before inline --data=", []string{"--future", `--data={"perm":"full_access"}`}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"api", "POST", route}, tc.flags...)
			for _, actual := range []bool{false, true} {
				c, reason, ok := ParseLarkCLIArgs(args, nil, false, actual)
				if !ok || reason != "" {
					t.Fatalf("actual=%v: not parsed: ok=%v reason=%q", actual, ok, reason)
				}
				if c.Body != tc.wantBody || c.OpaqueBody != tc.wantOpaque {
					t.Errorf("actual=%v: got body=%q opaque=%v, want body=%q opaque=%v", actual, c.Body, c.OpaqueBody, tc.wantBody, tc.wantOpaque)
				}
			}
		})
	}
}

// resolveLarkCLIModeDecision mirrors the ModeDefault / ModeBypass gate decision in approval/review.go and
// approval/runtime.go: an explicit "deny" from LarkDecision is final in every mode, whereas "confirm" on a
// bypass-safe non-outbound API call is auto-allowed only in ModeBypass.
func resolveLarkCLIModeDecision(cfg proto.AssistantLark, c LarkCall, mode string) string {
	decision := LarkDecision(cfg, c)
	if decision == "deny" || decision == "allow" {
		return decision
	}
	access := larkgateport.AccessFor(mode, true, false, false)
	if mode == proto.ModeBypass && access.BypassConfirmation(c.CLI && decision == "confirm", LarkBypassSafe(c), LarkCallUserMessageSend(c)) {
		return "allow"
	}
	return decision
}

// clusterFlagCount is how many flags each short-flag cluster the generators draw holds (#53177). No generator draws one
// as another flag's value.
var clusterFlagCount = map[string]int{"-hq": 2, "-ho": 2, "-hhq": 3, "-hq.": 2, "-hoout.bin": 2, "-hh=false": 2}

func drawSafeAPIOptionGroup(t *rapid.T, label string) []string {
	kind := rapid.IntRange(0, 15).Draw(t, label+"_kind")
	switch kind {
	case 0:
		return []string{"--json"}
	case 1:
		return []string{"--raw"}
	case 2:
		return []string{"--quiet"}
	case 3:
		return []string{"--as", rapid.SampledFrom([]string{"user", "bot"}).Draw(t, label+"_as")}
	case 4:
		val := rapid.SampledFrom([]string{"/tmp/out.json", "--data", `--data={"perm":"full_access"}`, "--json", "--", "-x"}).Draw(t, label+"_out")
		return []string{"--output", val}
	case 5:
		val := rapid.SampledFrom([]string{"/tmp/out.json", "--data", `--data={"perm":"full_access"}`, "--json", "--"}).Draw(t, label+"_o")
		return []string{"-o", val}
	case 6:
		return []string{"-q" + rapid.SampledFrom([]string{".", ".data", ".items[0]", "--data"}).Draw(t, label+"_qattached")}
	case 7:
		return []string{"-o" + rapid.SampledFrom([]string{"/tmp/out", "--data", "out.json"}).Draw(t, label+"_oattached")}
	case 8:
		return []string{"--output=" + rapid.SampledFrom([]string{"/tmp/out", "--data", "--json"}).Draw(t, label+"_outinline")}
	case 9:
		return []string{"--as=" + rapid.SampledFrom([]string{"user", "bot"}).Draw(t, label+"_asinline")}
	case 10:
		return []string{"--json=" + rapid.SampledFrom([]string{"true", "false"}).Draw(t, label+"_jsoninline")}
	case 11:
		return []string{"--params", rapid.SampledFrom([]string{`{"page_size":10}`, "--data", "--json"}).Draw(t, label+"_params")}
	case 12: // the cluster's last flag takes the next word, whatever it looks like; help is turned off again
		cluster := rapid.SampledFrom([]string{"-hq", "-ho", "-hhq"}).Draw(t, label+"_cluster")
		val := rapid.SampledFrom([]string{".", "out.bin", "--data", `--data={"perm":"full_access"}`, "--", "--json", "--help", "GET", "/open-apis/other"}).Draw(t, label+"_clusterval")
		return []string{cluster, val, rapid.SampledFrom([]string{"--help=false", "-h=false", "-hh=false"}).Draw(t, label+"_helpoff")}
	case 13:
		return []string{rapid.SampledFrom([]string{"-hq.", "-hoout.bin"}).Draw(t, label+"_clusterattached"), "--help=false"}
	case 14:
		return []string{"-hh=false"}
	default:
		return []string{"-q", rapid.SampledFrom([]string{".", ".data", "--data", "--"}).Draw(t, label+"_q")}
	}
}

func drawSafeAPIOptionGroups(t *rapid.T, label string, maxGroups int) []string {
	n := rapid.IntRange(0, maxGroups).Draw(t, label+"_n")
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, drawSafeAPIOptionGroup(t, label)...)
	}
	return out
}

func drawNonExactPermCaseVariant(t *rapid.T, label string) string {
	const base = "perm"
	// Pick a non-zero 4-bit mask so at least one character differs in case from "perm".
	mask := rapid.IntRange(1, (1<<len(base))-1).Draw(t, label+"_mask")
	var b strings.Builder
	for i := 0; i < len(base); i++ {
		ch := base[i]
		if mask&(1<<i) != 0 {
			ch -= 'a' - 'A'
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func buildAPIArgs(route string, preMethodOpts, betweenOpts, postPathOpts []string, dashDashPos int, extraAfterDash []string) []string {
	// dashDashPos: 0=none, 1=before method, 2=before path, 3=trailing after path
	args := []string{"api"}
	switch dashDashPos {
	case 1:
		args = append(args, preMethodOpts...)
		args = append(args, betweenOpts...)
		args = append(args, postPathOpts...)
		args = append(args, "--", "POST", route)
		args = append(args, extraAfterDash...)
	case 2:
		args = append(args, preMethodOpts...)
		args = append(args, "POST")
		args = append(args, betweenOpts...)
		args = append(args, postPathOpts...)
		args = append(args, "--", route)
		args = append(args, extraAfterDash...)
	case 3:
		args = append(args, preMethodOpts...)
		args = append(args, "POST")
		args = append(args, betweenOpts...)
		args = append(args, route)
		args = append(args, postPathOpts...)
		args = append(args, "--")
		args = append(args, extraAfterDash...)
	default:
		args = append(args, preMethodOpts...)
		args = append(args, "POST")
		args = append(args, betweenOpts...)
		args = append(args, route)
		args = append(args, postPathOpts...)
	}
	return args
}

// TestRapidLarkCLISplitTerminatedAndFlagValueInvariants pins the parser invariants shared by
// SplitTerminatedCLIArgs, SplitLarkCLIArgs, parseFlagValue, and flagValue:
// token conservation (a cluster counts as the flags it holds), "--" terminator boundary (excluding value-slot "--"), pflag last-value
// semantics, flag-arity skipping (e.g. --output --data), and fail-closed ambiguity on unknown flags.
func TestRapidLarkCLISplitTerminatedAndFlagValueInvariants(t *testing.T) {
	needsLarkGate(t)
	rapid.Check(t, func(t *rapid.T) {
		docID := rapid.StringMatching(`[A-Za-z0-9_-]{1,12}`).Draw(t, "docID")
		route := "/open-apis/drive/v1/permissions/" + docID + "/members"

		preOpts := drawSafeAPIOptionGroups(t, "pre", 2)
		midOpts := drawSafeAPIOptionGroups(t, "mid", 2)
		postOpts := drawSafeAPIOptionGroups(t, "post", 2)

		// Optionally emit 0..2 real --data options in postOpts, tracking expected last value.
		dataCount := rapid.IntRange(0, 2).Draw(t, "dataCount")
		wantSeen := dataCount > 0
		wantVal := ""
		trailingMissingData := false
		for i := 0; i < dataCount; i++ {
			shape := rapid.IntRange(0, 2).Draw(t, "dataShape")
			v := rapid.SampledFrom([]string{`{"perm":"view"}`, `{"perm":"full_access"}`, "", "   ", "@body.json", "-", "--json"}).Draw(t, "dataVal")
			switch shape {
			case 0:
				postOpts = append(postOpts, "--data", v)
				wantVal = v
			case 1:
				postOpts = append(postOpts, "--data="+v)
				wantVal = v
			case 2:
				if i == dataCount-1 {
					// Put missing-value --data only at the very end when no terminator follows.
					postOpts = append(postOpts, "--data")
					wantVal = ""
					trailingMissingData = true
				} else {
					postOpts = append(postOpts, "--data", v)
					wantVal = v
				}
			}
			if !trailingMissingData {
				postOpts = append(postOpts, drawSafeAPIOptionGroups(t, "betweenData", 1)...)
			}
		}

		injectUnknown, unknownShort := rapid.Bool().Draw(t, "injectUnknown"), false
		if injectUnknown {
			unk := rapid.SampledFrom([]string{"--future", "-z.", "-zq.", "-hz", "--labels"}).Draw(t, "unk")
			unknownShort = !strings.HasPrefix(unk, "--")
			// Each stays complete whether or not the unknown flag takes its first token, so the options after it keep
			// their own values.
			follow := rapid.SampledFrom([][]string{{"--json"}, {"--data={\"perm\":\"view\"}"}, {"--output", "--json"}}).Draw(t, "unkFollow")
			preOpts = append(append(preOpts, unk), follow...)
		}

		dashDashPos := rapid.IntRange(0, 3).Draw(t, "dashDashPos")
		if trailingMissingData {
			dashDashPos = 0 // keep missing --data at true end of argv
		}
		var extraAfter []string
		if dashDashPos != 0 && rapid.Bool().Draw(t, "hasExtraAfterDash") {
			extraAfter = rapid.SampledFrom([][]string{
				{"extra"},
				{"--data", `{"perm":"full_access"}`},
				{"--", "extra"},
				{"-hq", "."},
				{"-z."},
			}).Draw(t, "extraAfter")
		}

		args := buildAPIArgs(route, preOpts, midOpts, postOpts, dashDashPos, extraAfter)

		words, options, rest, lead, unresolved := larkgateport.SplitTerminatedCLIArgs(args, LarkCLIKnownBoolFlags, LarkCLIKnownValueFlags)
		words2, flags2, lead2, unresolved2 := SplitLarkCLIArgs(args)

		if !slices.Equal(words, words2) || lead != lead2 || unresolved != unresolved2 || !slices.Equal(flags2, append(slices.Clone(options), rest...)) {
			t.Fatalf("SplitLarkCLIArgs disagreed with SplitTerminatedCLIArgs for args=%q", args)
		}
		if unresolved != unknownShort {
			t.Fatalf("unresolved=%v for args=%q, want %v", unresolved, args, unknownShort)
		}
		want := len(args)
		for _, a := range args[:len(args)-len(rest)] { // nothing after the terminator is a flag
			if n := clusterFlagCount[a]; n > 0 {
				want += n - 1
			}
		}
		if len(words)+len(options)+len(rest) != want {
			t.Fatalf("token conservation violated for args=%q: words=%d options=%d rest=%d, want %d", args, len(words), len(options), len(rest), want)
		}
		if len(rest) > 0 {
			if rest[0] != "--" || !slices.Equal(args[len(args)-len(rest):], rest) {
				t.Fatalf("invalid terminator rest=%q for args=%q", rest, args)
			}
		}

		gotVal, gotSeen, gotAmb := parseFlagValue(options, "--data", "--json")
		if fv := flagValue(options, "--data", "--json"); fv != gotVal {
			t.Fatalf("flagValue(%q)=%q disagreed with parseFlagValue=%q", options, fv, gotVal)
		}
		if injectUnknown {
			if !gotAmb || gotVal != "" {
				t.Fatalf("unknown flag before dash token must be ambiguous: options=%q got=(%q, seen=%v, amb=%v)", options, gotVal, gotSeen, gotAmb)
			}
			return
		}
		if gotAmb {
			t.Fatalf("known flags unexpectedly ambiguous: options=%q", options)
		}
		if gotSeen != wantSeen || gotVal != wantVal {
			t.Fatalf("parseFlagValue(%q) = (%q, seen=%v), want (%q, seen=%v)", options, gotVal, gotSeen, wantVal, wantSeen)
		}
		if dashDashPos != 0 && len(rest) == 0 {
			t.Fatalf("terminator -- lost for args=%q (options=%q)", args, options)
		}
	})
}

// TestRapidLarkCLIBodyScopedDenyFailClosed pins the security invariant from #25899: on a route
// covered by a body-scoped deny rule, any matching, unreadable, ambiguous, empty/missing --data,
// unknown-flag-obscured, or extra-positional lark-cli api invocation fails closed to "deny" in
// both static and runtime argv parsing and under both ModeDefault and ModeBypass. An unknown short flag
// is refused before any rule is read (#53177).
func TestRapidLarkCLIBodyScopedDenyFailClosed(t *testing.T) {
	needsLarkGate(t)
	rule := func(action string, body map[string]any) proto.LarkRule {
		return proto.LarkRule{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: body, Action: action}
	}
	full := map[string]any{"perm": "full_access"}
	cfgDenyOnly := proto.AssistantLark{Rules: []proto.LarkRule{rule("deny", full)}}
	cfgDenyThenAllow := proto.AssistantLark{Rules: []proto.LarkRule{rule("deny", full), rule("allow", nil)}}

	rapid.Check(t, func(t *rapid.T) {
		docID := rapid.StringMatching(`[A-Za-z0-9_-]{1,12}`).Draw(t, "docID")
		route := "/open-apis/drive/v1/permissions/" + docID + "/members"
		preOpts := drawSafeAPIOptionGroups(t, "pre", 2)
		midOpts := drawSafeAPIOptionGroups(t, "mid", 2)
		postOpts := drawSafeAPIOptionGroups(t, "post", 2)

		// Optionally place a benign earlier --data before the failing/denied one to exercise last-value-wins.
		if rapid.Bool().Draw(t, "prefixBenignData") {
			preOpts = append(preOpts, "--data", `{"perm":"view"}`)
		}

		dashDashPos := rapid.IntRange(0, 3).Draw(t, "dashDashPos")
		var extraAfter []string
		wantOpaque, wantRefused := false, false

		category := rapid.IntRange(0, 9).Draw(t, "category")
		appendData := func(val string) {
			if rapid.Bool().Draw(t, "inlineData") {
				postOpts = append(postOpts, "--data="+val)
			} else {
				postOpts = append(postOpts, "--data", val)
			}
			postOpts = append(postOpts, drawSafeAPIOptionGroups(t, "afterData", 1)...)
		}

		switch category {
		case 0: // exact matching body (with optional extra keys)
			extraKey := rapid.SampledFrom([]string{"", "member_type", "type"}).Draw(t, "extraKey")
			obj := map[string]any{"perm": "full_access"}
			if extraKey != "" {
				obj[extraKey] = "openid"
			}
			b, err := json.Marshal(obj)
			if err != nil {
				t.Fatal(err)
			}
			appendData(string(b))
		case 1: // case-variant key (e.g. PERM, Perm, pErM) with any value
			k := drawNonExactPermCaseVariant(t, "caseKey")
			v := rapid.SampledFrom([]string{"full_access", "view", "edit"}).Draw(t, "caseVal")
			appendData(`{"` + k + `":"` + v + `"}`)
		case 2: // duplicate / case-folded duplicate key
			body := rapid.SampledFrom([]string{
				`{"perm":"view","perm":"full_access"}`,
				`{"perm":"view","perm":"view"}`,
				`{"perm":"view","PERM":"view"}`,
				`{"perm":"full_access","perm":"view"}`,
			}).Draw(t, "dupBody")
			appendData(body)
		case 3: // malformed JSON
			body := rapid.SampledFrom([]string{
				"not-json",
				"{bad",
				`'{"perm":"full_access"}'`,
				`{"perm":"view"} trailing`,
				"--json",
				"--",
			}).Draw(t, "malformedBody")
			appendData(body)
		case 4: // non-object JSON
			body := rapid.SampledFrom([]string{
				`[{"perm":"full_access"}]`,
				`[]`,
				`"full_access"`,
				`123`,
				`true`,
				`null`,
			}).Draw(t, "nonObjBody")
			appendData(body)
		case 5: // @file indirection
			file := rapid.SampledFrom([]string{"@body.json", "@/tmp/body.json", "@-"}).Draw(t, "atFile")
			appendData(file)
		case 6: // stdin
			appendData("-")
		case 7: // missing / empty / whitespace --data value
			wantOpaque = true
			sub := rapid.IntRange(0, 3).Draw(t, "emptyKind")
			switch sub {
			case 0:
				dashDashPos = 0 // trailing --data with no argument
				postOpts = append(postOpts, "--data")
			case 1:
				postOpts = append(postOpts, "--data", "")
			case 2:
				postOpts = append(postOpts, "--data=")
			case 3:
				ws := rapid.SampledFrom([]string{" ", "\t", "  \n "}).Draw(t, "ws")
				postOpts = append(postOpts, "--data", ws)
			}
		case 8: // unknown / ambiguous flag before a dash token
			wantOpaque = true
			unk := rapid.SampledFrom([]string{"--future", "-z.", "-zq.", "-hz", "-d", `-d{"perm":"full_access"}`, "-hdq", "--labels"}).Draw(t, "unk")
			wantRefused = !strings.HasPrefix(unk, "--")
			tail := rapid.SampledFrom([][]string{
				{"--data", `{"perm":"view"}`},
				{`--data={"perm":"full_access"}`},
				{"--output", "--data"},
				{"--json"},
			}).Draw(t, "unkTail")
			// A bare unknown flag before method/path consumes the next dash token and shifts a
			// non-dash value ahead of POST/route (causing ParseLarkCLIArgs to fail closed with ok=false).
			// Place that shape after method/path so the api parser + OpaqueBody path is exercised directly.
			if unk == "--future" && len(tail) == 2 && !strings.HasPrefix(tail[1], "-") {
				dashDashPos = rapid.SampledFrom([]int{0, 3}).Draw(t, "unkDashPos")
			}
			postOpts = append(postOpts, unk)
			postOpts = append(postOpts, tail...)
		case 9: // extra positional argument(s) before or after "--"
			wantOpaque = true
			if rapid.Bool().Draw(t, "extraAfterDash") {
				dashDashPos = rapid.IntRange(1, 3).Draw(t, "extraDashPos")
				extraAfter = rapid.SampledFrom([][]string{
					{"extra"},
					{"--data", `{"perm":"full_access"}`},
					{`{"perm":"full_access"}`},
					{"-hq", "."},
					{`-d{"perm":"full_access"}`},
				}).Draw(t, "extraTokens")
			} else {
				dashDashPos = 0
				postOpts = append(postOpts, "extra-arg")
			}
		}

		args := buildAPIArgs(route, preOpts, midOpts, postOpts, dashDashPos, extraAfter)

		for _, actual := range []bool{false, true} {
			c, reason, ok := ParseLarkCLIArgs(args, nil, false, actual)
			if wantRefused {
				if ok || reason != LarkCLIFlagsUnresolved {
					t.Fatalf("actual=%v args=%q: ok=%v reason=%q, want refused", actual, args, ok, reason)
				}
				continue
			}
			if !ok || reason != "" {
				t.Fatalf("actual=%v category=%d args=%q: failed to parse: ok=%v reason=%q", actual, category, args, ok, reason)
			}
			if c.Method != "POST" || c.Path != route {
				t.Fatalf("actual=%v args=%q: got %s %s, want POST %s", actual, args, c.Method, c.Path, route)
			}
			if wantOpaque && !c.OpaqueBody {
				t.Fatalf("actual=%v category=%d args=%q: OpaqueBody=false, want true (body=%q)", actual, category, args, c.Body)
			}
			for _, cfg := range []proto.AssistantLark{cfgDenyOnly, cfgDenyThenAllow} {
				if got := LarkDecision(cfg, c); got != "deny" {
					t.Fatalf("actual=%v category=%d args=%q: LarkDecision=%q, want deny (call=%+v)", actual, category, args, got, c)
				}
				for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
					if got := resolveLarkCLIModeDecision(cfg, c, mode); got != "deny" {
						t.Fatalf("actual=%v mode=%s category=%d args=%q: mode decision=%q, want deny", actual, mode, category, args, got)
					}
				}
			}
		}
	})
}

// TestRapidLarkCLIBodyScopedAllowAndRulePrecedence pins the positive and precedence invariants:
// clean allowed bodies and no-body calls (including --output --data where --data is another flag's
// value) are never misclassified as OpaqueBody or denied, ModeBypass still bypasses unblocked
// confirm decisions while ModeDefault keeps confirm, and rule precedence (allow-before-deny,
// allow-only, no rules, deny on another route) holds even for unreadable bodies.
func TestRapidLarkCLIBodyScopedAllowAndRulePrecedence(t *testing.T) {
	needsLarkGate(t)
	rule := func(action string, body map[string]any) proto.LarkRule {
		return proto.LarkRule{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: body, Action: action}
	}
	full := map[string]any{"perm": "full_access"}
	cfgDenyOnly := proto.AssistantLark{Rules: []proto.LarkRule{rule("deny", full)}}
	cfgDenyThenAllow := proto.AssistantLark{Rules: []proto.LarkRule{rule("deny", full), rule("allow", nil)}}
	cfgAllowBeforeDeny := proto.AssistantLark{Rules: []proto.LarkRule{rule("allow", nil), rule("deny", full)}}
	cfgAllowOnly := proto.AssistantLark{Rules: []proto.LarkRule{rule("allow", nil)}}
	cfgNoRules := proto.AssistantLark{}
	cfgOtherRouteDeny := proto.AssistantLark{Rules: []proto.LarkRule{{Method: "POST", Path: "/open-apis/im/**", Body: full, Action: "deny"}}}

	rapid.Check(t, func(t *rapid.T) {
		docID := rapid.StringMatching(`[A-Za-z0-9_-]{1,12}`).Draw(t, "docID")
		route := "/open-apis/drive/v1/permissions/" + docID + "/members"
		preOpts := drawSafeAPIOptionGroups(t, "pre", 2)
		midOpts := drawSafeAPIOptionGroups(t, "mid", 2)
		postOpts := drawSafeAPIOptionGroups(t, "post", 2)
		dashDashPos := rapid.IntRange(0, 3).Draw(t, "dashDashPos")

		hasData := rapid.Bool().Draw(t, "hasData")
		if hasData {
			// Optionally precede with an earlier --data (even one that would match deny) to verify last-value wins.
			if rapid.Bool().Draw(t, "earlierOverriddenData") {
				preOpts = append(preOpts, "--data", rapid.SampledFrom([]string{`{"perm":"full_access"}`, "not-json"}).Draw(t, "earlierVal"))
			}
			allowedBody := rapid.SampledFrom([]string{
				`{"perm":"view"}`,
				`{"perm":"edit"}`,
				`{"perm":"comment","member_type":"openid"}`,
				`{"member_type":"openid"}`,
				`{}`,
			}).Draw(t, "allowedBody")
			if rapid.Bool().Draw(t, "inlineAllowed") {
				postOpts = append(postOpts, "--data="+allowedBody)
			} else {
				postOpts = append(postOpts, "--data", allowedBody)
			}
			postOpts = append(postOpts, drawSafeAPIOptionGroups(t, "afterAllowedData", 1)...)
		} else if rapid.Bool().Draw(t, "decoyDataAsValue") {
			// Explicitly inject --data as another unambiguous value flag's argument; must never trigger OpaqueBody.
			decoy := rapid.SampledFrom([][]string{
				{"--output", "--data"},
				{"-o", "--data"},
				{"--output", `--data={"perm":"full_access"}`},
				{"--output=--data"},
				{"-o--data"},
				{"-q", "--data"},
			}).Draw(t, "decoy")
			postOpts = append(postOpts, decoy...)
		}

		args := buildAPIArgs(route, preOpts, midOpts, postOpts, dashDashPos, nil)

		for _, actual := range []bool{false, true} {
			c, reason, ok := ParseLarkCLIArgs(args, nil, false, actual)
			if !ok || reason != "" {
				t.Fatalf("actual=%v args=%q: failed to parse: ok=%v reason=%q", actual, args, ok, reason)
			}
			if c.Method != "POST" || c.Path != route {
				t.Fatalf("actual=%v args=%q: got %s %s, want POST %s", actual, args, c.Method, c.Path, route)
			}
			if c.OpaqueBody {
				t.Fatalf("actual=%v args=%q: unexpected OpaqueBody=true (body=%q)", actual, args, c.Body)
			}
			if got := LarkDecision(cfgDenyOnly, c); got != "confirm" {
				t.Fatalf("actual=%v args=%q: denyOnly got %q, want confirm", actual, args, got)
			}
			if got := resolveLarkCLIModeDecision(cfgDenyOnly, c, proto.ModeDefault); got != "confirm" {
				t.Fatalf("actual=%v args=%q: ModeDefault denyOnly got %q, want confirm", actual, args, got)
			}
			if got := resolveLarkCLIModeDecision(cfgDenyOnly, c, proto.ModeBypass); got != "allow" {
				t.Fatalf("actual=%v args=%q: ModeBypass denyOnly got %q, want allow", actual, args, got)
			}
			if got := LarkDecision(cfgDenyThenAllow, c); got != "allow" {
				t.Fatalf("actual=%v args=%q: denyThenAllow got %q, want allow", actual, args, got)
			}
			for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
				if got := resolveLarkCLIModeDecision(cfgDenyThenAllow, c, mode); got != "allow" {
					t.Fatalf("actual=%v mode=%s args=%q: denyThenAllow got %q, want allow", actual, mode, args, got)
				}
			}
		}

		// Precedence on an unreadable or opaque body: allow-before-deny and non-body-rule configs stay unaffected.
		unreadableArgs := []string{"api", "POST", route, "--data", rapid.SampledFrom([]string{"not-json", "", "@body.json", "-", `{"PERM":"full_access"}`}).Draw(t, "precBad")}
		badCall, _, ok := ParseLarkCLIArgs(unreadableArgs, nil, false, true)
		if !ok {
			t.Fatalf("unreadable precedence args=%q failed to parse", unreadableArgs)
		}
		if got := LarkDecision(cfgAllowBeforeDeny, badCall); got != "allow" {
			t.Fatalf("allowBeforeDeny(%q) = %q, want allow", unreadableArgs, got)
		}
		if got := LarkDecision(cfgAllowOnly, badCall); got != "allow" {
			t.Fatalf("allowOnly(%q) = %q, want allow", unreadableArgs, got)
		}
		if got := LarkDecision(cfgNoRules, badCall); got != "confirm" {
			t.Fatalf("noRules(%q) = %q, want confirm", unreadableArgs, got)
		}
		if got := LarkDecision(cfgOtherRouteDeny, badCall); got != "confirm" {
			t.Fatalf("otherRouteDeny(%q) = %q, want confirm", unreadableArgs, got)
		}
	})
}
