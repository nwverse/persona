package approval

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/machineops"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// ownerConversation is a local assistant conversation of the owner in one permission mode.
type ownerConversation struct {
	Tools
	mode string
}

func (ownerConversation) AssistantOriginCwd(string) (string, string)        { return "", "" }
func (c ownerConversation) CommandContext(string, bool) (_, _, _ string)    { return c.mode, "", "" }
func (ownerConversation) CommandPivot(string) (*proto.ContentTaint, string) { return nil, "" }
func (ownerConversation) CommandRole(string) (bool, bool)                   { return true, true }
func (ownerConversation) DirectSession(string) bool                         { return false }
func (ownerConversation) GuestLocation(string, bool) (string, bool, bool)   { return "", false, false }
func (ownerConversation) TranscriptOf(string) string                        { return "" }
func (ownerConversation) FileBoundaryDecision(context.Context, string, string, string, json.RawMessage, []string) writeboundary.Decision {
	return writeboundary.Decision{}
}
func (ownerConversation) ResolveWriteBoundary(context.Context, proto.Interaction, writeboundary.Decision) (proto.Resolution, bool, error) {
	panic("unexpected write boundary")
}

// A body-scoped deny on `lark-cli api` holds in the static Bash gate and in the runtime shim alike, with no card, for a
// body the gate cannot read as well as for an exact match (#25899). Everything else keeps its mode's behavior.
func TestLarkCLIBodyScopedDeny(t *testing.T) {
	const session, route = "11111111-1111-4111-8111-111111111111", "/open-apis/drive/v1/permissions/doc1/members"
	for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
		for _, tc := range []struct {
			name, data, file string
			args             []string // instead of the usual order with data
			deny             bool
		}{
			{name: "exact", data: `{"perm":"full_access"}`, deny: true},
			{name: "case variant", data: `{"PERM":"full_access"}`, deny: true},
			{name: "duplicate key", data: `{"perm":"view","perm":"full_access"}`, deny: true},
			{name: "malformed", data: "not-json", deny: true},
			{name: "file", data: "@body.json", file: `{"perm":"full_access"}`, deny: true},
			{name: "malformed file", data: "@body.json", file: "not-json", deny: true},
			{name: "method and path after --", args: []string{"api", "--data", `{"perm":"full_access"}`, "--", "POST", route}, deny: true},
			{name: "path after --", args: []string{"api", "--data", `{"perm":"full_access"}`, "POST", "--", route}, deny: true},
			{name: "after attached jq", args: []string{"api", "POST", route, "-q.", "--data", `{"perm":"full_access"}`}, deny: true},
			{name: "allowed", data: `{"perm":"view"}`},
			{name: "allowed after --", args: []string{"api", "--data", `{"perm":"view"}`, "--", "POST", route}},
			{name: "allowed after attached jq", args: []string{"api", "POST", route, "-q.", "--data", `{"perm":"view"}`}},
		} {
			cwd := t.TempDir()
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(cwd, "body.json"), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args := tc.args
			if args == nil {
				args = []string{"api", "POST", route, "--data", tc.data}
			}
			check := func(t *testing.T, gate Gate) string {
				command := "lark-cli " + larkgateport.ShellJoinCLI(args, osproc.ShellQuote)
				decision, _, err := gate.Check(t.Context(), session, cwd, command, proto.Interaction{SessionID: session, Cwd: cwd})
				if err != nil {
					t.Fatal(err)
				}
				return decision
			}
			undecided := "deny" // the owner declines the card default mode asks with; Full access asks nothing
			if mode == proto.ModeBypass {
				undecided = "allow"
			}
			for entry, run := range map[string]struct {
				decide func(*testing.T, Gate) string
				want   string // for the body the rule does not refuse
				asks   bool
			}{
				"static": {check, undecided, true},
				"static with a shim": {func(t *testing.T, gate Gate) string {
					if _, err := gate.link.Proxy().OpenSession("lark-cli", session, false, false); err != nil {
						t.Fatal(err)
					}
					return check(t, gate)
				}, "", false}, // left to the shim
				"shim": {func(t *testing.T, gate Gate) string {
					if gate.ApproveCLI(t.Context(), session, false, false, nodeproto.CLIInvocation{Args: args, Cwd: cwd}, "").Allow {
						return "allow"
					}
					return "deny"
				}, undecided, true},
			} {
				t.Run(mode+"/"+tc.name+"/"+entry, func(t *testing.T) {
					var connection larkgate.Connection
					connection.Policy().Publish(connection.Policy().Snapshot(), proto.AssistantLark{
						CLI:   &proto.LarkCLI{Bin: filepath.Join(cwd, "lark-cli")},
						Rules: []proto.LarkRule{{Method: "POST", Path: "/open-apis/drive/v1/permissions/*/members", Body: map[string]any{"perm": "full_access"}, Action: "deny"}},
					}, time.Now().Add(time.Hour))
					link := connection.Bind(localSessions{}, localSessions{}, nil, true, log.New(io.Discard, "", 0))
					t.Cleanup(link.Proxy().Close)
					cards := 0
					owner, rows := ownerConversation{mode: mode}, record.New(nil, nil)
					paths := guest.NewPaths(cwd, cwd, func() ([]string, execassistant.ProjectMarkers) { return nil, execassistant.ProjectMarkers{} }, execassistant.PathResolver{RealPath: filepath.Clean}, nil)
					gate := New(link, connection.Lookup(nil), func(context.Context, proto.Interaction) (proto.Resolution, bool, error) {
						cards++
						return proto.Resolution{Allow: new(false)}, true, nil
					}).
						WithSessions(owner, guest.NewSessions(paths, rows, owner, func(string, bool) string { return "" }, "/"), rows).
						WithFiles(cwd, cwd, &machineops.WorkRoots{}, nil).
						WithTools(owner, owner)

					want, wantCards := run.want, 0
					if tc.deny {
						want = "deny"
					} else if run.asks && mode == proto.ModeDefault {
						wantCards = 1
					}
					if got := run.decide(t, gate); got != want || cards != wantCards {
						t.Errorf("got %q with %d cards, want %q with %d", got, cards, want, wantCards)
					}
				})
			}
		}
	}
}
