package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// manager.json's assistant.auto_memory: false reaches the node in proto.AssistantLark (#31570). Conversations in the
// assistant's own directory then start without the shared memory: Claude Code without autoMemoryDirectory and with
// auto memory disabled, the other runtimes without the memory section. The health space keeps its own, and nothing
// changes while the manager has not turned it off.
func TestAutoMemoryOffStartsAssistantConversationsWithoutTheMemory(t *testing.T) {
	n := newOneMemoryNode(t)
	ctx := context.Background()
	writeNote(t, n.shared, "owner-pref.md", "Owner prefers concise summaries.\n", time.Time{})
	n.state.put("ordinary-claude", sessionState{Launcher: "claude", Cwd: n.cwd, Origin: "user", OriginKnown: true})
	n.state.put("ordinary-runtime", sessionState{Launcher: "agy", Cwd: n.cwd, Origin: "user", OriginKnown: true})

	n.larkCfg, n.larkCfgAt = proto.AssistantLark{}, time.Now().Add(time.Hour)
	if n.autoMemoryOff(ctx, n.cwd) {
		t.Fatal("auto memory is off although the manager did not turn it off")
	}
	if inst := n.runtimeInstructions(n.cwd, n.memoryForUse(n.cwd)); inst == "" {
		t.Fatal("the default runtime instructions lost the memory section")
	}
	if _, ok := n.sessionAllowsMemoryTools("ordinary-runtime"); !ok {
		t.Fatal("a remote runtime lost its memory tools by default")
	}

	n.larkCfg = proto.AssistantLark{AutoMemoryOff: true}
	if !n.autoMemoryOff(ctx, n.cwd) {
		t.Fatal("the assistant's directory keeps its memory with assistant.auto_memory false")
	}
	if n.autoMemoryOff(ctx, n.health) || n.autoMemoryOff(ctx, "") {
		t.Fatal("the switch reached the health space or a start without a directory")
	}

	// Claude: the start's policy reads the switch, and its settings drop the directory and disable auto memory.
	if c := n.assistantCompactionPolicy("claude", n.cwd, "", modelExecution{}); !c.autoMemoryOff {
		t.Fatal("the Claude start policy missed the switch")
	}
	if c := n.assistantCompactionPolicy("claude", n.health, "", modelExecution{}); c.autoMemoryOff {
		t.Fatal("the health space's Claude start lost its memory")
	}
	path, err := n.assistantCompactionSettings("ordinary-claude", n.cwd, "", assistantCompaction{profile: n.privateProfile, autoMemoryOff: true})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := readLauncherSettings(path, n.cwd, n.home)
	if err != nil {
		t.Fatal(err)
	}
	if dir, has := settings["autoMemoryDirectory"]; has {
		t.Errorf("settings kept autoMemoryDirectory %v with auto memory off", dir)
	}
	if env, _ := settings["env"].(map[string]any); env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("settings env CLAUDE_CODE_DISABLE_AUTO_MEMORY = %v, want \"1\"", env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}

	// A remote runtime gets no memory tools, and the others no memory section when the start passes no directory, as
	// an Inbox one does.
	if _, ok := n.sessionAllowsMemoryTools("ordinary-runtime"); ok {
		t.Fatal("a remote runtime kept its memory tools with auto memory off")
	}
	if inst := n.runtimeInstructions(n.cwd, ""); inst != "" {
		t.Fatalf("runtime instructions without a memory directory = %q, want none", inst)
	}
}
