package node

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// End-to-end node check: a resting TRAE CLI pane in classic herdr (where PaneReportResume claims the pane with
// synthetic agent_status=idle and Source=termherdr.ResumeSource) whose visible output combines Markdown numbered lists and `> `
// blockquotes above the `❯` composer stays Done rather than Blocked, and accepts outgoing sends without dialog_open.
func TestTraexIdleMarkdownReplyDoesNotReportBlockedInHerdr(t *testing.T) {
	n, f, home := herdrNode(t)
	writeTraexOwner(t, home, threadMain, os.Getpid())
	seedTraexPane(os.Getpid(), "w1:p2")
	ageTraexStatus("w1:p2")

	rule := strings.Repeat("─", 76)
	idleScreen := "◆ Summary of findings:\n\n" +
		"1. Configuration check\n" +
		"   > Loaded default retry settings from config.yaml.\n" +
		"   >\n" +
		"1. Compatibility notes\n" +
		"   > 1. Legacy v1 endpoint remains disabled by default\n" +
		"   > 2. Existing v2 tokens validate without changes\n\n" +
		"2. Verification results\n" +
		"   > All unit tests passed.\n\n" +
		"3. Cleanup plan\n" +
		"   > Remove temporary flag after validation.\n\n" +
		"  Worked for 18s • 3:37 PM\n" + rule + "\n" +
		"❯ \x1b[2mSummarize recent commits\x1b[0m\n" +
		"  model · ~/demo · Context 12% left\n"

	claimed := map[string]any{
		"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "cwd": "/work/app",
		"agent": traexAgent, "agent_status": proto.StatusIdle, "terminal_title": "Summary | /work/app",
		"agent_session": map[string]any{"source": termherdr.ResumeSource, "agent": traexAgent, "kind": "id", "value": threadMain},
	}
	f.reply("session.snapshot", snapshot(nil, nil, []any{claimed}, []any{claimed}))
	f.setScreen("w1:p2", idleScreen)

	rows := byID(listSessions(t, n))
	if got := rows[threadMain]; got.Status != proto.StatusDone || got.AttentionReason != "" {
		t.Fatalf("idle TRAE CLI session with Markdown list/blockquote = %+v, want status %q and empty attention", got, proto.StatusDone)
	}
	if err := n.terminalInput().Check(context.Background(), "w1:p2", n.cli(traexAgent), inputwire.SendOptions{}); err != nil {
		t.Fatalf("checkPaneFor refused idle TRAE CLI composer: %v", err)
	}

	const draft = "1. Draft follow-up item"
	ageTraexStatus("w1:p2")
	f.setScreen("w1:p2", rule+"\n❯ "+draft+"\n  model · ~/demo · Context 12% left\n")
	if got := byID(listSessions(t, n))[threadMain]; got.Status != proto.StatusDone || got.AttentionReason != "" {
		t.Fatalf("numbered draft session = %+v, want Done with no attention", got)
	}
	code, data := refusalOf(t, n.terminalInput().Check(context.Background(), "w1:p2", n.cli(traexAgent), inputwire.SendOptions{}))
	if code != "input_draft" || data["draft"] != draft || data["delivered"] != "none" {
		t.Fatalf("numbered draft send refusal = %q %+v", code, data)
	}

	// When a real Folder access dialog replaces the composer, the same pane reports Blocked.
	ageTraexStatus("w1:p2")
	f.setScreen("w1:p2", "  Folder access\n  /work/app\n\n  Do you trust the contents of this directory?\n\n❯ 1. Yes, continue\n  2. No, quit\n\n  enter continue  |  esc quit\n")
	rows = byID(listSessions(t, n))
	if got := rows[threadMain]; got.Status != proto.StatusBlocked {
		t.Fatalf("TRAE CLI session on Folder access dialog = %+v, want status %q", got, proto.StatusBlocked)
	}
	if code, _ := refusalOf(t, n.terminalInput().Check(context.Background(), "w1:p2", n.cli(traexAgent), inputwire.SendOptions{})); code != "dialog_open" {
		t.Fatalf("Folder access send refusal = %q, want dialog_open", code)
	}

	ageTraexStatus("w1:p2")
	f.setScreen("w1:p2", "  Choose a profile\n\n> 1. Default\n  2. Custom\n\nesc quit\n")
	if got := byID(listSessions(t, n))[threadMain]; got.Status != proto.StatusBlocked {
		t.Fatalf("ASCII picker session = %+v, want Blocked", got)
	}
	if code, _ := refusalOf(t, n.terminalInput().Check(context.Background(), "w1:p2", n.cli(traexAgent), inputwire.SendOptions{})); code != "dialog_open" {
		t.Fatalf("ASCII picker send refusal = %q, want dialog_open", code)
	}
}

// writeMetaRollout writes a rollout whose first line is a session_meta shaped like a compatible CLI / Codex ones (all values made up).
func writeMetaRollout(t *testing.T, home, id, payload string, mtime time.Time) {
	t.Helper()
	day := filepath.Join(home, "sessions", mtime.Format("2006"), mtime.Format("01"), mtime.Format("02"))
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(day, "rollout-"+mtime.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	line := `{"timestamp":"` + mtime.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":` + payload + "}\n"
	if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func writeOwner(t *testing.T, n *Node, thread string, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(n.traexHome(), "thread-writer-locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, thread+".owner.json")
	if err := os.WriteFile(p, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`,"process_name":"TRAE CLI"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

const (
	threadMain     = "01a00000-0000-7000-8000-00000000000a"
	threadGuardian = "01a00000-0000-7000-8000-00000000000b"
	threadOld      = "01a00000-0000-7000-8000-00000000000c"
	threadNew      = "01a00000-0000-7000-8000-00000000000d"
)
