package orca

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
)

func TestCloseProcessTreeRefusesOtherWork(t *testing.T) {
	procs := map[int]hostproc.Proc{
		1: hostproc.NewProc(0, "pts1", "zsh"),
		2: hostproc.NewProc(1, "pts1", "claude"),
	}
	if !closeProcessTree(procs, 1, 2) || closeProcessTree(procs, 1, 0) {
		t.Fatal("only the original shell and foreground task process may remain for task acceptance")
	}
	procs[3] = hostproc.NewProc(2, "", "background worker")
	if closeProcessTree(procs, 1, 2) {
		t.Fatal("accepted a background child with no controlling terminal")
	}
	delete(procs, 2)
	delete(procs, 3)
	procs[4] = hostproc.NewProc(0, "pts1", "background job")
	if closeProcessTree(procs, 1, 0) {
		t.Fatal("accepted an unrelated process sharing the terminal")
	}
}

func TestRootShellLoginChild(t *testing.T) {
	procs := map[int]hostproc.Proc{
		10: hostproc.NewProc(0, "tty1", "login"),
		11: hostproc.NewProc(10, "tty1", "zsh"),
	}
	if got := rootShell(procs, 10); got != 11 {
		t.Fatalf("rootShell = %d, want login's shell child 11", got)
	}
	procs[20] = hostproc.NewProc(0, "tty2", "zsh")
	if got := rootShell(procs, 20); got != 20 {
		t.Fatalf("rootShell of a shell root = %d, want 20", got)
	}
}

func TestOwnerMatchesAgentReceiptChecks(t *testing.T) {
	owner := NewTerminalOwner("orca:tab1:leaf1", "wt-1", "term-1", "inc-1", 42, "birth", "", "")
	agent := host.Agent{
		PaneID:      "orca:tab1:leaf1",
		WorkspaceID: "wt-1",
		Tokens: map[string]string{
			orcahost.HandleToken:      "term-1",
			orcahost.IncarnationToken: "inc-1",
		},
	}
	if !OwnerMatchesAgent(owner, "orca:tab1:leaf1", agent) {
		t.Fatal("exact receipt match was rejected")
	}
	// Mismatched state pane, workspace, handle, incarnation, or missing tokens must all reject.
	if OwnerMatchesAgent(owner, "orca:other:leaf1", agent) {
		t.Error("accepted mismatched state pane")
	}
	badWS := agent
	badWS.WorkspaceID = "wt-other"
	if OwnerMatchesAgent(owner, "orca:tab1:leaf1", badWS) {
		t.Error("accepted mismatched workspace")
	}
	badHandle := agent
	badHandle.Tokens = map[string]string{orcahost.HandleToken: "term-2", orcahost.IncarnationToken: "inc-1"}
	if OwnerMatchesAgent(owner, "orca:tab1:leaf1", badHandle) {
		t.Error("accepted mismatched handle token")
	}
	badInc := agent
	badInc.Tokens = map[string]string{orcahost.HandleToken: "term-1", orcahost.IncarnationToken: "inc-2"}
	if OwnerMatchesAgent(owner, "orca:tab1:leaf1", badInc) {
		t.Error("accepted mismatched incarnation token")
	}
	emptyOwner := NewTerminalOwner("orca:tab1:leaf1", "wt-1", "", "inc-1", 42, "birth", "", "")
	if OwnerMatchesAgent(emptyOwner, "orca:tab1:leaf1", agent) {
		t.Error("accepted empty handle in receipt")
	}
}

func TestShellMatchesCloseAndTaskForeground(t *testing.T) {
	if !ShellMatchesClose(42, "/w/proj/.", 42, "/w/proj") {
		t.Fatal("clean cwd and matching pid rejected")
	}
	if !ShellMatchesClose(42, "/w/proj/.", 42, "") {
		t.Fatal("empty expected cwd should allow match")
	}
	if ShellMatchesClose(42, "/w/proj", 0, "/w/proj") {
		t.Error("zero expected pid accepted")
	}
	if ShellMatchesClose(42, "/w/proj", 43, "/w/proj") {
		t.Error("different expected pid accepted")
	}
	if ShellMatchesClose(42, "/w/proj", 42, "/w/other") {
		t.Error("different expected cwd accepted")
	}
	if ShellMatchesClose(42, "", 42, "/w/proj") {
		t.Error("empty shell cwd accepted when expected cwd is set")
	}
	if !TaskForegroundMatches("/usr/local/bin/claude", "claude") || !TaskForegroundMatches("codex", "codex") {
		t.Error("expected foreground agent match failed")
	}
	if TaskForegroundMatches("", "claude") || TaskForegroundMatches("vi", "claude") || TaskForegroundMatches("codex", "claude") {
		t.Error("unexpected foreground agent match succeeded")
	}
}
