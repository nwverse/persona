package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// The other cases are with taskapp.ResolveInboxScope.
func TestScopeFromRepoTag(t *testing.T) {
	repo, keys := Scope(&record.InboxItem{Source: "github", Connector: &assistantwire.InboxConnector{Tags: []connector.Tag{{Key: "repo", Value: "Example/Project"}}}})
	if _, none := Scope(&record.InboxItem{}); repo != "example/project" || len(keys) != 0 || len(none) != 0 {
		t.Errorf("repo tag: %s %v, without one: %v", repo, keys, none)
	}
}

func TestTaskOfRepoByWorkingDirectory(t *testing.T) {
	if !TaskOfRepo(todobook.Todo{Agents: []todobook.TodoAgent{{Cwd: "/home/u/src/project-fix-12"}}}, "example/project") {
		t.Fatal("task of project worktree matches the repository")
	}
	if TaskOfRepo(todobook.Todo{Agents: []todobook.TodoAgent{{Cwd: "/home/u/src/other"}}}, "example/project") {
		t.Fatal("unrelated worktree does not match the repository")
	}
}
