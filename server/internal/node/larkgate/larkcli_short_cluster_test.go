package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A cluster is read flag by flag, so the route, the body and the switches match what lark-cli runs (#53177).
func TestParseLarkCLIShortClusters(t *testing.T) {
	w10d2WireModuleGate()
	const body = `{"perm":"full_access"}`
	for _, tc := range []struct {
		name             string
		args             []string
		path, risk, body string
	}{
		{"value in the next word", []string{"api", "POST", "-ho", "out.bin", "--help=false", "/x", "--data", body}, "/x", "", body},
		{"jq in the next word", []string{"api", "POST", "-hq", ".", "--help=false", "/x", "--data", body}, "/x", "", body},
		{"attached value", []string{"api", "POST", "/x", "-oout.bin", "--data", body}, "/x", "", body},
		{"attached value after a switch", []string{"api", "POST", "/x", "-hoout.bin", "--help=false", "--data", body}, "/x", "", body},
		{"switches", []string{"api", "POST", "/x", "-hh", "--help=false", "--data", body}, "/x", "", body},
		{"switch turned off in the cluster", []string{"api", "POST", "/x", "--help", "-hh=false", "--data", body}, "/x", "", body},
		{"help stays on", []string{"api", "POST", "/x", "-hq", "."}, "/api/POST//x", "read", ""},
		{"shortcut", []string{"im", "+messages-send", "-hq", ".", "--help=false", "--text", "hi"}, "/im/+messages-send", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, deny, ok := ParseLarkCLIArgs(tc.args, func([]string) string { return "" }, false, true)
			if !ok || deny != "" || c.Path != tc.path || c.Risk != tc.risk || c.Body != tc.body {
				t.Fatalf("path=%q risk=%q body=%q deny=%q ok=%v", c.Path, c.Risk, c.Body, deny, ok)
			}
		})
	}
}

// Full access turns an unclassified call into an allowed one, so a cluster the gate cannot read has to be refused.
func TestParseLarkCLIRefusesUnresolvedShortFlags(t *testing.T) {
	for _, args := range [][]string{
		{"api", "POST", "-hx", "out.bin", "/x"},
		{"api", "POST", "-x", "out.bin", "/x"},
		{"api", "POST", "-h=", "/x"},
		{"-x", "api", "POST", "/x"},
		{"-ho", "api", "POST", "POST", "/x", "--help=false"},
		{"im", "-hq", "+messages-send", ".", "--help=false"},
		{"im", "messages", "-hq", "create", ".", "--help=false"},
	} {
		for _, actual := range []bool{false, true} {
			if c, deny, ok := ParseLarkCLIArgs(args, nil, false, actual); ok || deny == "" {
				t.Errorf("%q actual=%v: path=%q deny=%q ok=%v, want refused", args, actual, c.Path, deny, ok)
			}
		}
	}
}

// Help inside a cluster must not hide that an unquoted expansion may turn it off again.
func TestClassifyShortClusterHelpWithExpansion(t *testing.T) {
	needsLarkGate(t)
	v := classifyLark(`lark-cli im +messages-send -hh --text $X`, nil, "", fakeRisk)
	if got := cliGateTestAction(v); got == "allow" {
		t.Fatalf("allowed: %+v", v)
	}
	if got := larkFileReadLoops(`for id in $(cat ids.txt); do lark-cli im +messages-send --text "$id" -hh; done`, fakeRisk); got {
		t.Fatal("help in a cluster made a send a read loop")
	}
}

// An attached short value holding an expansion stays unclassified before the shell has run.
func TestParseLarkCLIAttachedShortExpansion(t *testing.T) {
	for _, arg := range []string{"-o$OUT", "-ho$OUT", "-q=$OUT"} {
		if c, _, ok := ParseLarkCLIArgs([]string{"api", "GET", "/x", arg}, nil, false, false); ok {
			t.Errorf("%s: classified as %q", arg, c.Path)
		}
	}
}

// Clusters, "--" and a body the gate has to read, in one call (#53177, #25899). lark-cli 1.0.101 was run offline with
// --dry-run on each form: runs says that it sends the request, and otherwise it stops with a usage error. A body-scoped
// deny holds either way, and the gate must never read another route or an earlier body.
func TestLarkCLIClusterTerminatorAndBody(t *testing.T) {
	needsLarkGate(t)
	const (
		route  = "/open-apis/drive/v1/permissions/doc1/members"
		denied = `{"perm":"full_access"}`
		view   = `{"perm":"view"}`
	)
	rules := []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"}}
	for _, tc := range []struct {
		name string
		args []string // after `api`
		runs bool
		want string // the decision, or "refused" before any rule is read
	}{
		{"cluster, then the path after --", []string{"POST", "-hq", ".", "--help=false", "--data", denied, "--", route}, true, "deny"},
		{"cluster, then method and path after --", []string{"-ho", "out", "--help=false", "--data", denied, "--", "POST", route}, true, "deny"},
		{"attached cluster before a trailing --", []string{"POST", route, "-hq.", "--help=false", "--data", denied, "--"}, true, "deny"},
		{"cluster takes an inline body as its value", []string{"POST", "-ho", "--data=" + view, "--help=false", route, "--data=" + denied}, true, "deny"},
		{"cluster, then the last body wins", []string{"POST", route, "-hq", ".", "--help=false", "--data", view, "--data", denied}, true, "deny"},
		{"cluster switched off, then the json switch", []string{"POST", route, "-hh=false", "--json", "--data", denied}, true, "deny"},
		{"cluster, then a body in quotes the CLI strips", []string{"POST", route, "-hq", ".", "--help=false", "--data='" + denied + "'"}, true, "deny"},
		{"cluster, then an empty body", []string{"POST", route, "-hq", ".", "--help=false", "--data="}, true, "deny"},
		{"cluster takes -- as its value", []string{"POST", "-hq", "--", "--help=false", route, "--data", denied}, false, "deny"},
		{"cluster takes --, and another -- ends the flags", []string{"POST", "-hq", "--", "--help=false", "--data", denied, "--", route}, false, "deny"},
		{"cluster takes --data, leaving its body an argument", []string{"POST", route, "-hq", "--data", denied, "--help=false"}, false, "deny"},
		{"cluster takes --data before the real one", []string{"POST", route, "-hq", "--data", "--help=false", "--data", denied}, false, "deny"},
		{"cluster, then no body value", []string{"POST", route, "-hq", ".", "--help=false", "--data"}, false, "deny"},
		{"cluster after --", []string{"POST", "--data", view, "--", route, "-hq", "."}, false, "deny"},
		{"help after -- turns nothing off", []string{"POST", "--data", view, "--", route, "--help=false"}, false, "deny"},
		{"unknown short flag after --", []string{"POST", route, "--", "-d", denied}, false, "deny"},
		{"unknown short flag with the body attached", []string{"POST", route, "-d" + denied}, false, "refused"},
		{"unknown short flag in a cluster", []string{"POST", route, "-hd", denied, "--help=false"}, false, "refused"},
		{"unknown short flag in a cluster before --", []string{"-hd", denied, "--help=false", "--", "POST", route}, false, "refused"},

		{"allowed body, cluster, path after --", []string{"POST", "-hq", ".", "--help=false", "--data", view, "--", route}, true, "confirm"},
		{"allowed body wins over a denied one", []string{"POST", "-ho", "--data=" + denied, "--help=false", "--data", denied, "--data", view, "--", route}, true, "confirm"},
		{"no body, cluster before a trailing --", []string{"POST", route, "-hq.", "--help=false", "--"}, true, "confirm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, actual := range []bool{false, true} { // the static gate's argv, then the runtime shim's
				c, reason, ok := ParseLarkCLIArgs(append([]string{"api"}, tc.args...), nil, false, actual)
				if tc.want == "refused" {
					if ok || reason != LarkCLIFlagsUnresolved {
						t.Errorf("actual=%v: ok=%v reason=%q, want refused", actual, ok, reason)
					}
					continue
				}
				if !ok || reason != "" || c.Method != "POST" || c.Path != route || c.Risk != "" {
					t.Fatalf("actual=%v runs=%v: %s %s risk=%q ok=%v reason=%q", actual, tc.runs, c.Method, c.Path, c.Risk, ok, reason)
				}
				if got := LarkDecision(proto.AssistantLark{Rules: rules}, c); got != tc.want {
					t.Errorf("actual=%v runs=%v: got %s, want %s (body=%q opaque=%v)", actual, tc.runs, got, tc.want, c.Body, c.OpaqueBody)
				}
			}
		})
	}
}
