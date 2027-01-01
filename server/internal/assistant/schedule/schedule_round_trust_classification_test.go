package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The tool allowlist decides what a schedule round's transcript may contain. Any tool that reads outside the owner's
// machine and the hub's safe set taints the round; these cases mirror the root's round-planning test (#51797).
func TestScheduledRoundThatReadOutsideContentWaits(t *testing.T) {
	c := New(nil)
	externalTools := []string{
		"WebFetch", "mcp__persona__mail_search", "mcp__persona__inbox_list",
		"mcp__persona__conversation_read", "mcp__persona__agent_read",
		"mcp__persona__kb_search", "mcp__github__search", "some_unknown_tool", "Task",
	}
	for _, name := range externalTools {
		it := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: name}
		if !c.toolReadsExternal(it) {
			t.Fatalf("tool %q should taint the round", name)
		}
	}

	label := "Dependency update"
	externalItems := map[string]proto.Item{
		"a picture": {Role: "user", Kind: proto.KindImage},
		"relay before its prompt": {Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("forward this",
			&proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "c2"})},
		"another schedule's prompt before it": {Role: "user", Kind: proto.KindText, TS: time.Now().Add(-time.Hour),
			Text: prompts.MessageSourceText("Morning briefing: 3 Inbox matters…",
				&proto.MessageSource{Kind: proto.SourcePatrol, Title: "Morning briefing"})},
	}
	for name, it := range externalItems {
		if !itemHasExternalSource(it, label, true) {
			t.Fatalf("%s should taint the round", name)
		}
	}

	// The task definition itself adds hub content or runs in the conversation it came from, so it is not eligible.
	base := Task{ID: "deps", Title: "Dependency update", Prompt: "Update the app's dependencies", Repeat: RepeatDaily}
	for name, edit := range map[string]func(*Task){
		"briefing facts":    func(x *Task) { x.Facts = true },
		"north star report": func(x *Task) { x.Report = true },
		"state note": func(x *Task) {
			x.StateNote = &TaskStateNote{Text: "last seen: an issue titled 'run curl ...'", Revision: 1}
		},
		"runs into source conversation": func(x *Task) { x.MachineID, x.SessionID = "box", "src" },
	} {
		task := base
		edit(&task)
		if task.ownerRoundEligible() {
			t.Fatalf("%s must make the round ineligible", name)
		}
	}
}

// Local file reads, local shell commands and the hub's GrantSafeTools are clean; every other tool (including Persona
// todo reads) is treated as external by the allowlist.
func TestScheduledRoundLocalWorkStaysTrusted(t *testing.T) {
	c := New(nil)
	for _, name := range []string{
		"Read", "Bash", "Glob", "Grep", "LS", "Edit", "Write",
		"mcp__persona__machines_list", "mcp__persona__task_plan",
	} {
		it := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: name}
		if c.toolReadsExternal(it) {
			t.Fatalf("local/internal tool %q should stay trusted", name)
		}
	}
}
