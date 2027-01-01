package launchtest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChildCase describes the caller at admission and the expected node request.
type ChildCase struct {
	Name, Ceiling, Current, Proof, Want, Mode string
}

// modelessAgents take no permission mode at start, so their requests name none.
var modelessAgents = []string{"omp", "traex", "pi"}

// Modeless reports whether the child's Agent takes no permission mode.
func (tc ChildCase) Modeless() bool { return slices.Contains(modelessAgents, tc.Launcher()) }

// Launchers is the target computer's list.
func (tc ChildCase) Launchers() []proto.Launcher {
	l := proto.Launcher{Name: tc.Launcher(), Agent: tc.Launcher()}
	if tc.Name == "overwide-narrow" { // lists fewer modes than the start names
		l.PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass)
	}
	return []proto.Launcher{l}
}

func ChildCases(tool, source string) []ChildCase {
	var cases []ChildCase
	for _, tc := range []ChildCase{
		{"enforced", "readonly", "plan", "", "readonly", "plan"},
		{"planning", "workspace", "plan", "", "workspace", "plan"},
		{"workspace", "workspace", "default", "prompting", "workspace", "default"},
		{"tightened", "full", "bypassPermissions", "prompting", "workspace", "default"},
		{"explicit-workspace", "full", "bypassPermissions", "bypass", "workspace", "acceptEdits"},
		{"too-wide", "workspace", "default", "prompting", "", ""},
		{"unreported", "workspace", "default", "prompting", "workspace", "default"},
		{"full", "full", "bypassPermissions", "bypass", "full", "bypassPermissions"},
		{"rechecked", "workspace", "default", "prompting", "workspace", "default"},
		{"missing", "full", "bypassPermissions", "", "", ""},
		{"misbound", "full", "bypassPermissions", "bypass", "", ""},
		{"unknown", "full", "unknown", "bypass", "", ""},
		{"overwide", "workspace", "default", "prompting", "workspace", "default"},
	} {
		switch tc.Name {
		case "too-wide", "explicit-workspace":
			if source != "trusted" || tool == "task_spawn" {
				continue
			}
		case "unreported", "rechecked", "tightened", "misbound", "overwide":
			if source != "trusted" {
				continue
			}
		}
		cases = append(cases, tc)
	}
	if source == "trusted" {
		for _, mode := range []string{"acceptEdits", "auto"} {
			cases = append(cases,
				ChildCase{mode, "workspace", mode, "prompting", "workspace", mode},
				ChildCase{mode + "-bypass", "workspace", mode, "prompting", "", ""},
				ChildCase{"bound-" + mode, "workspace", "bypassPermissions", "bypass", "workspace", mode},
			)
		}
		cases = append(cases,
			ChildCase{"bound-plan", "workspace", "bypassPermissions", "bypass", "workspace", "plan"},
			ChildCase{"prompting-no-mode", "workspace", "", "prompting", "workspace", "default"},
			ChildCase{"prompting-unknown", "workspace", "unknown", "prompting", "workspace", "default"},
		)
		for _, agent := range modelessAgents {
			cases = append(cases,
				ChildCase{agent, "full", "bypassPermissions", "bypass", "full", "bypassPermissions"},
				ChildCase{agent + "-accept", "workspace", "acceptEdits", "prompting", "workspace", "acceptEdits"},
				ChildCase{agent + "-missing", "full", "bypassPermissions", "", "", ""},
			)
			if tool != "a2a_send" { // refuses after it answered
				cases = append(cases, ChildCase{agent + "-readonly", "readonly", "plan", "", "", ""})
			}
		}
		if tool != "task_spawn" {
			cases = append(cases, ChildCase{"overwide-narrow", "workspace", "acceptEdits", "prompting", "workspace", "acceptEdits"})
		}
		if tool == "a2a_send" {
			cases = append(cases, ChildCase{"explicit-accept", "workspace", "acceptEdits", "prompting", "workspace", "acceptEdits"})
		}
	}
	if tool == "task_spawn" && source == "trusted" {
		cases = append(cases,
			ChildCase{"codex-plan", "full", "plan", "", "readonly", "plan"},
			ChildCase{"claude-default", "full", "default", "bypass", "workspace", "default"},
			ChildCase{"codex-default", "workspace", "default", "bypass", "workspace", "default"},
			ChildCase{"claude-bound", "workspace", "bypassPermissions", "bypass", "workspace", "default"},
			ChildCase{"claude-plan", "full", "plan", "", "readonly", "plan"},
			ChildCase{"no-assignment-proof", "full", "", "", "", ""},
		)
	}
	return cases
}

// Request creates a real checkout for the write and commit tests.
func (tc ChildCase) Request(t *testing.T, tool, source, spawn string) (json.RawMessage, string) {
	t.Helper()
	dir := "/code/app"
	if (tc.Name == "full" || tc.Name == "workspace" || tc.Name == "rechecked") && source == "trusted" {
		dir = filepath.ToSlash(t.TempDir())
		checkoutGit(t, dir, "init", "-q")
		commitChildFile(t, dir, "parent")
	}
	raw := spawn
	switch tool {
	case "dispatch_start":
		raw = `{"machine":"box","cwd":"/code/app","launcher":"codex","prompt":"Check the result"}`
	case "a2a_send":
		raw = `{"machine_id":"box","cwd":"/code/app","launcher":"codex","message_id":"child-test","text":"Check the result"}`
	}
	if tc.Name == "explicit-workspace" || tc.Name == "too-wide" {
		request := "workspace"
		if tc.Name == "too-wide" {
			request = "full"
		}
		raw = strings.Replace(raw, `"launcher"`, `"capability":"`+request+`","launcher"`, 1)
	}
	if strings.HasSuffix(tc.Name, "-bypass") {
		field := `"permission_mode":"bypassPermissions",`
		if tool == "dispatch_start" {
			field = `"capability":"full",`
		}
		raw = strings.Replace(raw, "{", "{"+field, 1)
	}
	if tc.Name == "explicit-accept" {
		raw = strings.Replace(raw, "{", `{"permission_mode":"acceptEdits",`, 1)
	}
	raw = strings.Replace(raw, `"launcher":"codex"`, `"launcher":"`+tc.Launcher()+`"`, 1)
	return json.RawMessage(strings.ReplaceAll(raw, "/code/app", dir)), dir
}

func (tc ChildCase) Caller(row proto.Session, tool, source, dir string) proto.Session {
	row.PermissionMode = tc.Current
	if tool == "task_spawn" {
		row.Cwd = dir
	}
	switch source {
	case "guest":
		row.Origin = "meeting"
	case "inbox":
		row.Origin = "inbox"
	case "unverified":
		row.Status = proto.StatusOffline
	}
	return row
}

func (tc ChildCase) Reply(args map[string]any, row *proto.Session) *proto.StartInstead {
	if id, ok := args["session_id"].(string); ok {
		row.SessionID = id
	}
	row.PermissionMode, _ = args["permission_mode"].(string)
	switch tc.Name {
	case "unreported":
		row.PermissionMode = ""
	case "overwide", "overwide-narrow":
		row.PermissionMode = proto.ModeBypass
	}
	return nil
}

// Check compares every node start and the final receipt. The supervised
// sibling works in the same checkout and commits its own file.
func (tc ChildCase) Check(t *testing.T, tool, source, dir string, starts []map[string]any, calls []assistantwire.DeviceCall, failed bool, text string) {
	t.Helper()
	if source != "trusted" || tc.Want == "" {
		if source == "trusted" && (tc.Name == "missing" || tc.Name == "no-assignment-proof") && !strings.Contains(text, "verify") {
			t.Errorf("no explanation for the missing permission observation: %s", text)
		}
		var reason string
		switch tc.Name {
		case "archived", "deleted", "hidden":
			reason = "The sending session was closed."
		case "lower":
			reason = "permissions were reduced"
		case "readonly":
			reason = "read-only"
		case "boundary":
			reason = "boundaries changed"
		}
		if !strings.Contains(text, reason) {
			t.Errorf("expected a refusal explaining %q in %s", reason, text)
		}
		if !failed || len(starts) != 0 || text == "" {
			t.Fatalf("expected refusal, got %q and %d starts", text, len(starts))
		}
		return
	}
	wantStarts := 1
	if tc.Name == "full" && tool == "task_spawn" {
		wantStarts++
	}
	if len(starts) != wantStarts {
		t.Fatalf("%d starts: %s", len(starts), text)
	}
	if strings.HasPrefix(tc.Name, "overwide") {
		for _, c := range calls {
			if c.Method == "session.interrupt" && failed {
				return
			}
		}
		t.Fatalf("wider runtime was not interrupted: %s", text)
	}
	if failed {
		t.Fatal(text)
	}
	var sent any = tc.Mode
	if tc.Modeless() {
		sent = nil
	}
	for i, start := range starts {
		if start["permission_mode"] != sent || start["enforce_readonly"] != nil || start["cwd"] != dir || tc.Name == "planning" && start["plan_then"] != "acceptEdits" {
			t.Fatalf("start mode=%v readonly=%v then=%v cwd=%v receipt=%s", start["permission_mode"], start["enforce_readonly"], start["plan_then"], start["cwd"], text)
		}
		if tc.Name == "full" || tc.Name == "workspace" || tc.Name == "rechecked" {
			commitChildFile(t, start["cwd"].(string), []string{"child", "sibling"}[i])
			if n := checkoutGit(t, dir, "rev-list", "--count", "HEAD"); n != fmt.Sprint(i+2) {
				t.Fatalf("commit count %q", n)
			}
		}
	}
	observed := tc.Mode
	if tc.Name == "unreported" || tc.Modeless() {
		observed = "unverified"
	}
	for _, token := range []string{"capability=" + tc.Want, "permission_mode=" + tc.Mode, "enforce_readonly=false", "observed=" + observed} {
		if !strings.Contains(text, token) {
			t.Errorf("missing %q in %s", token, text)
		}
	}
}

func checkoutGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Fixture", "-c", "user.email=me@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %s (%v)", args[0], out, err)
	}
	return strings.TrimSpace(string(out))
}

func commitChildFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
		t.Fatal(err)
	}
	checkoutGit(t, dir, "add", "--", name)
	checkoutGit(t, dir, "commit", "-qm", name, "--", name)
	if got := checkoutGit(t, dir, "show", "HEAD:"+name); got != name {
		t.Fatalf("committed %q got %q", name, got)
	}
	if got := checkoutGit(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("working tree %q", got)
	}
}

func (tc ChildCase) Launcher() string {
	if agent, _, _ := strings.Cut(tc.Name, "-"); agent == "claude" || slices.Contains(modelessAgents, agent) {
		return agent
	}
	return "codex"
}

func (tc ChildCase) ParentLaunch() assistantwire.ResolvedLaunchWire {
	r := assistantwire.ResolvedLaunchWire{Runtime: tc.Launcher(), Capability: tc.Ceiling, LegacyMode: tc.Current, PlanThen: "acceptEdits"}
	if strings.HasPrefix(tc.Name, "bound-") {
		r.LegacyMode = strings.TrimPrefix(tc.Name, "bound-")
	} else if strings.HasSuffix(tc.Name, "-plan") {
		r.LegacyMode = ""
	}
	return r
}

// QueuedCases describes changes after admission and before the node receives a start.
func QueuedCases() []ChildCase {
	var cases []ChildCase
	for _, name := range []string{"exit", "missing-parent", "archived", "deleted", "hidden", "disconnected", "unlisted-machine", "switched", "external-turn", "unknown-mode", "lower", "readonly", "boundary", "legacy-write"} {
		tc := ChildCase{name, "full", "bypassPermissions", "bypass", "full", "bypassPermissions"}
		switch name {
		case "archived", "deleted", "hidden", "lower", "readonly", "boundary":
			tc.Want, tc.Mode = "", ""
		}
		cases = append(cases, tc)
	}
	return append(cases, ChildCase{"legacy-read", "readonly", "plan", "", "readonly", "plan"})
}

func (tc ChildCase) PendingID(t *testing.T, text string) string {
	t.Helper()
	mode := tc.Mode
	if mode == "" { // A later revocation must not have prevented admission.
		mode = tc.Current
	}
	var view assistantwire.A2ATaskView
	if json.Unmarshal([]byte(text), &view) != nil || view.ID == "" || view.PermissionMode != mode || !strings.Contains(text, "Pending start") {
		t.Fatalf("expected a pending %s launch: %s", mode, text)
	}
	return view.ID
}

func (tc ChildCase) AfterAdmission(row proto.Session) (proto.Session, assistantwire.ResolvedLaunchWire) {
	limit := tc.ParentLaunch()
	switch tc.Name {
	case "exit":
		row.Status = proto.StatusOffline
	case "archived":
		row.Archived = true
	case "deleted":
		row.SetDeleted(true)
	case "hidden":
		row.SetHiddenByDirectory(true)
	case "switched":
		row.Status = proto.StatusInterrupted
	case "lower":
		row.PermissionMode = proto.ModeDefault
	case "unknown-mode":
		row.PermissionMode = "unknown"
	case "readonly":
		limit.Capability, limit.LegacyMode = "readonly", proto.ModePlan
	case "boundary":
		limit.BoundaryConstraints = &proto.BoundaryConstraints{NoFileWrites: true}
	}
	return row, limit
}
