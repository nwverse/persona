package book

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
)

type RepositoryTask struct {
	title, continues, reuseTodo string
	skipped                     bool
	warnings                    *[]string
}

func RepositoryWarnings(n int, skip map[int]bool, task func(int) RepositoryTask, refsAt func(int) (map[string]bool, error), open func() []Todo, linksOf func(string) ([]string, error), logf func(string, ...any)) ([]string, error) {
	var warnings []string

	var linked []dispatchmatch.LinkedRepoTodo
	loaded := false
	for i := range n {
		t := task(i)
		if (skip != nil && skip[i]) || t.skipped {
			continue
		}
		refs, err := refsAt(i)
		if err != nil {
			// URL validation stays a hard input boundary even though link overlap is advisory.
			return nil, fmt.Errorf("task %d: %w", i+1, err)
		}
		if strings.TrimSpace(t.continues) != "" || t.reuseTodo != "" || len(refs) == 0 {
			continue
		}
		if !loaded {
			openTodos := open()
			for _, todo := range openTodos {
				links, err := linksOf(todo.ID)
				if err != nil {
					logf("dispatch reuse: repository links unavailable for %s: %v", todo.ID, err)
					continue
				}
				linked = append(linked, dispatchmatch.NewLinkedRepoTodo(todo.ID, todo.Title, links))
			}
			loaded = true
		}
		conflicts, _, _ := dispatchmatch.MatchRepositoryDuplicates(linked, refs)
		if len(conflicts) == 0 {
			continue
		}
		warning := dispatchmatch.FormatRepositoryDuplicateWarning(i+1, t.title, conflicts)
		if !slices.Contains(*t.warnings, warning) {
			*t.warnings = append(*t.warnings, warning)
		}
		warnings = append(warnings, warning)
	}
	return warnings, nil
}

func NewRepositoryTask(title, continues, reuse string, skipped bool, warnings *[]string) RepositoryTask {
	return RepositoryTask{title, continues, reuse, skipped, warnings}
}
