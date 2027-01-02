package inboxlink

import (
	"strings"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/prompts"
)

func taskOpen(t todobook.Todo) bool { return t.DoneAt == nil && !t.Cancelled() }

// NeedsUser reports whether t is an open supervised task waiting on an owner needs_user decision that was not already
// returned to supervision for recheck or restate.
func NeedsUser(t todobook.Todo) bool {
	if !taskOpen(t) || t.Supervision == nil {
		return false
	}
	return t.Supervision.StateOf(t) == todobook.ReviewNeedsUser && !t.Supervision.OwnerDecisionReturned()
}

// TaskOfRepo reports whether a task names a repository in its text, active working directory or spaces.
func TaskOfRepo(t todobook.Todo, repo string) bool {
	paths := make([]string, 0, len(t.Agents)+len(t.Spaces))
	for _, a := range t.Agents {
		if a.DismissedAt == nil {
			paths = append(paths, a.Cwd)
		}
	}
	for _, sp := range t.Spaces {
		paths = append(paths, sp.Space)
	}
	return taskapp.TaskMatchesRepo(TaskText(t), paths, repo)
}

// TaskText is the task text used by repository and evidence matching.
func TaskText(t todobook.Todo) string {
	return t.PRURL + "\n" + strings.Join(t.PRs, "\n") + "\n" + t.Title + "\n" + t.Notes
}

// ScopeTasks keeps only tasks whose repository or thread scope matches the inbox item.
func ScopeTasks(book *todobook.Book, repo string, keys []string, tasks []prompts.InboxTask) []prompts.InboxTask {
	return taskapp.ScopeInboxTasks(repo, keys, tasks, func(id string) (bool, string, bool) {
		t, ok := book.Now(id)
		return ok && repo != "" && TaskOfRepo(t, repo), t.Title + "\n" + t.Notes, ok
	})
}
