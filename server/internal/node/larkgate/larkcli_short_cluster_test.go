package larkgate

import "testing"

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
