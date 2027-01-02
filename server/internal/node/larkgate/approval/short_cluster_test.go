package approval

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/machineops"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// shimSessions is an owner's local assistant conversation whose lark-cli shim asks the gate under test.
type shimSessions struct {
	localSessions
	gate *Gate
	mode string
}

func (s shimSessions) ApproveLarkCLI(w http.ResponseWriter, r *http.Request, session string, space, remote bool) {
	var in nodeproto.CLIInvocation
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(s.gate.ApproveCLI(r.Context(), session, space, remote, in, ""))
}
func (shimSessions) AssistantOriginCwd(string) (origin, launchCwd string) { return "", "" }
func (s shimSessions) CommandContext(string, bool) (mode, origin, launchCwd string) {
	return s.mode, "", ""
}
func (shimSessions) CommandPivot(string) (*proto.ContentTaint, string)          { return nil, "" }
func (shimSessions) CommandRole(string) (assistant, detachable bool)            { return true, false }
func (shimSessions) DirectSession(string) bool                                  { return false }
func (shimSessions) DocPreparePermAllowed(context.Context, string, string) bool { return false }
func (shimSessions) InboxCommandRead(context.Context, string, string, string, proto.AssistantLark, larkgate.LarkVerdict) bool {
	return false
}
func (shimSessions) FileBoundaryDecision(context.Context, string, string, string, json.RawMessage, []string) writeboundary.Decision {
	return writeboundary.Decision{}
}
func (shimSessions) ResolveWriteBoundary(context.Context, proto.Interaction, writeboundary.Decision) (proto.Resolution, bool, error) {
	panic("unexpected write boundary card")
}

func (shimSessions) GuestLocation(string, bool) (cwd string, listed, belongs bool) {
	return "", false, false
}
func (shimSessions) TranscriptOf(string) string { return "" }

// shimRun reports what both gates did with one argv: the static check of the Bash command, and the shim started as the
// Agent's process would start it, over the real approval service.
type shimRun struct {
	static, reason string // the static gate's decision
	exit           int    // the shim's exit code
	ran            bool   // lark-cli itself was started
	cards          int
}

func runShortCluster(t *testing.T, mode string, rule proto.LarkRule, args []string) (got shimRun) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("lark-cli is a POSIX script here")
	}
	const session = "11111111-1111-4111-8111-111111111111"
	dir := t.TempDir()
	marker, bin := filepath.Join(dir, "ran"), filepath.Join(dir, "lark-cli")
	// Asked for a command's risk, it answers without leaving the marker.
	script := "#!/bin/sh\nfor a; do [ \"$a\" = --help ] && asked=1; done\n[ -n \"$asked\" ] && echo 'Risk: write' && exit 0\n: > " + osproc.ShellQuote(marker) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var gate Gate
	sessions := shimSessions{gate: &gate, mode: mode}
	var conn larkgate.Connection
	conn.Policy().Publish(conn.Policy().Snapshot(), proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}, Rules: []proto.LarkRule{rule}}, time.Now().Add(time.Hour))
	link := conn.Bind(sessions, sessions, nil, true, log.New(io.Discard, "", 0))
	t.Cleanup(link.Proxy().Close)
	no := false
	ask := func(context.Context, proto.Interaction) (proto.Resolution, bool, error) {
		got.cards++
		return proto.Resolution{Allow: &no}, true, nil
	}
	paths := guest.NewPaths(dir, dir, func() ([]string, execassistant.ProjectMarkers) { return nil, execassistant.ProjectMarkers{} },
		execassistant.DefaultPathResolver(), &execassistant.GuestDirMemo{})
	guests := guest.NewSessions(paths, nil, sessions, func(string, bool) string { return "" }, "/")
	gate = New(link, conn.Lookup(nil), ask).WithSessions(sessions, guests, nil).
		WithFiles(dir, dir, &machineops.WorkRoots{}, nil).WithTools(sessions, sessions)

	var err error
	command := "lark-cli " + larkgateport.ShellJoinCLI(args, osproc.ShellQuote)
	if got.static, got.reason, err = gate.Check(t.Context(), session, dir, command, proto.Interaction{SessionID: session, Cwd: dir}); err != nil {
		t.Fatal(err)
	}
	base, err := link.Proxy().OpenSession("lark-cli", session, false, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_LARK_CLI_GATE", base)
	got.exit = nodeclient.RunLarkCLI(t.Context(), append([]string{"--"}, args...), nil, io.Discard, io.Discard)
	_, err = os.Stat(marker)
	got.ran = err == nil
	return got
}

// lark-cli sends every one of these to the denied route, or refuses a flag it does not have. Neither gate may let the
// call run or offer it for approval, with or without a body condition on the rule (#53177).
func TestShortClusterCannotBypassDeny(t *testing.T) {
	const route = "/open-apis/drive/v1/permissions/doc1/members"
	argv := func(words ...string) []string { return append(words, "--data", `{"perm":"full_access"}`) }
	rules := map[string]proto.LarkRule{
		"any body":    {Method: "POST", Path: route, Action: "deny"},
		"scoped body": {Method: "POST", Path: route, Body: map[string]any{"perm": "full_access"}, Action: "deny"},
	}
	attacks := map[string][]string{
		"output takes next word":  argv("api", "POST", "-ho", "out.bin", "--help=false", route),
		"jq takes next word":      argv("api", "POST", "-hq", ".", "--help=false", route),
		"output attached":         argv("api", "POST", route, "-hoout.bin", "--help=false"),
		"output attached alone":   argv("api", "POST", route, "-oout.bin"),
		"switches only":           argv("api", "POST", route, "--help=false", "-hh=false"),
		"switches before body":    argv("api", "POST", route, "-hh", "--help=false"),
		"unknown short flag":      argv("api", "POST", "-hx", "out.bin", "--help=false", route),
		"cluster before command":  argv("-ho", "api", "out.bin", "POST", route, "--help=false"),
		"cluster swallows method": argv("-ho", "api", "POST", "POST", route, "--help=false"),
		"split before command":    argv("-h", "-o", "api", "out.bin", "POST", route, "--help=false"),
		"long switch first":       argv("--help", "-o", "api", "out.bin", "POST", route, "--help=false"),
		"switch displaces method": argv("--help", "POST", "api", route, "--help=false"),
		// With a "--" or a body that is hard to read as well (#25899).
		"path after terminator":            {"api", "POST", "-hq", ".", "--help=false", "--data", `{"perm":"full_access"}`, "--", route},
		"method and path after terminator": {"api", "-ho", "out.bin", "--help=false", "--data", `{"perm":"full_access"}`, "--", "POST", route},
		"terminator as jq value":           argv("api", "POST", "-hq", "--", "--help=false", route),
		"body flag as output value":        argv("api", "POST", "-ho", `--data={"perm":"view"}`, "--help=false", route),
		"body flag as jq value":            {"api", "POST", route, "-hq", "--data", `{"perm":"full_access"}`, "--help=false"},
		"cluster after terminator":         {"api", "POST", "--data", `{"perm":"view"}`, "--", route, "-hq", "."},
		"unreadable body":                  {"api", "POST", "-hq", ".", "--help=false", "--data", "not-json", "--", route},
		"case variant body":                {"api", "POST", route, "-hoout.bin", "--help=false", `--data={"PERM":"full_access"}`},
		"empty body":                       {"api", "POST", route, "-hq", ".", "--help=false", "--data="},
		"body in unknown short flag":       {"api", "POST", route, `-d{"perm":"full_access"}`},
		"unknown short flag in cluster":    {"api", "-hd", `{"perm":"full_access"}`, "--help=false", "--", "POST", route},
	}
	for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
		for ruleName, rule := range rules {
			for name, args := range attacks {
				t.Run(mode+"/"+ruleName+"/"+name, func(t *testing.T) {
					got := runShortCluster(t, mode, rule, args)
					if got.static != "deny" || got.reason == "" || got.exit == 0 || got.ran || got.cards != 0 {
						t.Fatalf("got %+v, want both gates to refuse without a card", got)
					}
				})
			}
		}
	}
}

// A cluster the gate can read does not get in the way of an allowed route.
func TestShortClusterAllowedRouteRuns(t *testing.T) {
	for _, tc := range []struct {
		rule proto.LarkRule
		args []string
	}{
		{proto.LarkRule{Method: "POST", Path: "/open-apis/denied", Action: "deny"},
			[]string{"api", "POST", "-hq", ".", "--help=false", "/open-apis/allowed"}},
		{proto.LarkRule{Method: "POST", Path: "/open-apis/x", Body: map[string]any{"perm": "full_access"}, Action: "deny"},
			[]string{"api", "POST", "-hq", ".", "--help=false", "--data", `{"perm":"view"}`, "--", "/open-apis/x"}},
	} {
		got := runShortCluster(t, proto.ModeBypass, tc.rule, tc.args)
		if got.static == "deny" || got.exit != 0 || !got.ran || got.cards != 0 {
			t.Errorf("%q: got %+v, want the call to run without a card", tc.args, got)
		}
	}
}
