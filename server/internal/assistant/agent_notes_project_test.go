//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task filed under a knowledge-base project carries that project's working rules in full, without the planner
// repeating the slug in agent_notes.
func TestAgentNotesDispatchTaskProjectCarriesItsNote(t *testing.T) {
	s, f := newQuietService(t)
	f.hello.KB = &assistantwire.KBSettings{}
	archive := t.TempDir()
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: archive})
	t.Cleanup(s.knowledge.End)
	setSettings(t, s, func(v *Settings) { v.AgentNotesDispatch = new(true) })
	if _, err := kbEng(t, s).Apply(kb.KindProject, "billing", kb.Update{Log: "Billing project"}); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"projects/billing": "# Billing\nRun the ledger fixtures.",
		"projects/other":   "# Other\nIndex-only content.",
	} {
		dir := filepath.Join(archive, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "agent-notes.md"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.answerNode(proto.MethodGitStatus, func(string, json.RawMessage) (any, error) {
		return proto.RepositoryIdentity{}, nil
	})
	startPlanTask(t, s, json.RawMessage(`{"tasks":[{"title":"Check ledger","prompt":"Check the build","machine":"box","cwd":"/code/ledger","launcher":"codex","project":"billing"}]}`))
	starts := startsOf(f)
	if len(starts) != 1 {
		t.Fatalf("session starts: %v", starts)
	}
	_, block, _ := strings.Cut(starts[0]["prompt"].(string), "<persona-agent-notes>")
	block, _, _ = strings.Cut(block, "</persona-agent-notes>")
	if !strings.Contains(block, "Run the ledger fixtures.") || strings.Contains(block, "Index-only content.") ||
		!strings.Contains(block, "projects/other/agent-notes.md") {
		t.Fatalf("the task's project note was not carried in full: %q", block)
	}
}

// An Agent's MCP server can list its tools before the manager links the Agent to its task. The revision watch must
// then bring the knowledge tools once the link lands, instead of leaving the first list in place.
func TestAgentKnowledgeToolsArriveAfterLateTaskLink(t *testing.T) {
	ctx := context.Background()
	s, f := newQuietService(t)
	f.hello.KB = &assistantwire.KBSettings{}
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: t.TempDir()})
	t.Cleanup(s.knowledge.End)
	task, err := s.createTodo(ctx, "Lookup", "", "assistant-session", "")
	if err != nil {
		t.Fatal(err)
	}
	knowledgeTools := func(tools []proto.Tool) []string {
		var out []string
		for _, tool := range tools {
			if slices.Contains(agentKnowledgeToolNames, tool.Name) {
				out = append(out, tool.Name)
			}
		}
		return out
	}
	before, cursor := discoveryTools(t, s.sessionMCPToolsSince(ctx, "box", "worker", false, false, ""))
	if got := knowledgeTools(before); len(got) != 0 {
		t.Fatalf("an unlinked session listed %v", got)
	}
	result := make(chan map[string]any, 1)
	go func() { result <- s.sessionMCPToolsSince(t.Context(), "box", "worker", false, false, cursor) }()
	if err := s.linkTodoAgent(ctx, task.ID, "box", "worker", task.Title, "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	after, _ := discoveryTools(t, <-result)
	if got := knowledgeTools(after); !slices.Equal(got, agentKnowledgeToolNames) {
		t.Fatalf("after the link the watch listed %v, want %v", got, agentKnowledgeToolNames)
	}
}
