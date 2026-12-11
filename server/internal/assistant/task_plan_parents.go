package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type planParentEvidence struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

type planParentCandidate struct {
	TodoID          string               `json:"todo_id"`
	Title           string               `json:"title"`
	SuggestedPartOf string               `json:"suggested_part_of"`
	Evidence        []planParentEvidence `json:"evidence"`
}

type planParentPreview struct {
	TaskNumber       int                   `json:"task_number"`
	PartOf           string                `json:"part_of,omitempty"`
	ConfirmParent    bool                  `json:"confirm_parent"`
	ParentCandidates []planParentCandidate `json:"parent_candidates,omitempty"`
}

// previewPlanParents reads the relationship signals before the normal plan can save a card or dispatch.
func (s *Service) previewPlanParents(ctx context.Context, machine, self string, tasks []PlanTask) (string, error) {
	result := make([]planParentPreview, len(tasks))
	refs := make([]map[string]bool, len(tasks))
	var needsCandidates, needsLinks bool
	for i, task := range tasks {
		result[i].TaskNumber = i + 1
		result[i].PartOf = strings.TrimSpace(task.PartOf)
		if task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || result[i].PartOf != "" {
			continue
		}
		links, err := planRepositoryReferences(task)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		refs[i] = links
		needsCandidates = true
		needsLinks = needsLinks || len(links) > 0
	}
	if needsCandidates {
		s.findPlanParents(ctx, machine, self, tasks, refs, needsLinks, result)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return "Parent preview only. No plan was saved or dispatched. For confirm_parent, verify the scope and choose explicitly: " +
		"continue the original delivery with continues and continues_why, set part_of for a separate delivery in the same matter, " +
		"or leave it unset for independent work. Use after only for a prerequisite. Call task_plan again without preview_parents to dispatch.\n" +
		string(raw), nil
}

func (s *Service) findPlanParents(ctx context.Context, machine, self string, tasks []PlanTask, refs []map[string]bool, needsLinks bool, result []planParentPreview) {
	if self == "" {
		return
	}
	current, _ := s.todoOfSession(ctx, machine, self)
	request := s.briefOrigin(ctx, machine, self).Request
	isHost := s.hostDirs(ctx)
	isLeader := s.isLeader(ctx, self)
	// Match within the caller's task scope. Follow only part_of to a root within that same scope.
	book := map[string]Todo{}
	s.todos.mu.RLock()
	var matchIDs []string
	for id, todo := range s.todos.todos {
		if todo.Cancelled() {
			continue
		}
		supervisor := supervisorOf(*todo)
		owned := id == current.ID || todo.Origin == self || supervisor == self ||
			(supervisor == "" && todo.DirectionID == self && isLeader)
		if owned || (todo.Origin == "" && supervisor == "" && todo.DirectionID == "") {
			book[id] = copyTodoLocked(todo)
		}
		if owned {
			matchIDs = append(matchIDs, id)
		}
	}
	s.todos.mu.RUnlock()
	slices.Sort(matchIDs)
	candidates := make([][]planParentCandidate, len(tasks))
	var checkIDs []string
	seen := map[string]bool{}
	for _, id := range matchIDs {
		todo := book[id]
		root := planParentRoot(book, todo)
		if root == "" {
			continue
		}
		var links []string
		if needsLinks {
			links, _ = s.savedPlanRepositoryLinks(ctx, id) // A missing signal cannot turn into a suggestion.
			slices.Sort(links)
		}
		var source string
		if id == current.ID {
			source = "Source session is bound to this open task."
		} else if request != nil && request.MessageID != "" && request.Conversation != "" {
			if brief, ok := s.briefOfTodo(id); ok && brief.Request != nil &&
				brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID {
				source = "Task brief cites the same owner message."
			}
		}
		for i, task := range tasks {
			if refs[i] == nil || slices.Contains(cleanIDs(task.After), root) {
				continue
			}
			var evidence []planParentEvidence
			if source != "" {
				evidence = append(evidence, planParentEvidence{"source_task", source})
			}
			for _, link := range links {
				if refs[i][link] {
					evidence = append(evidence, planParentEvidence{"repository_link", link})
					break
				}
			}
			if similar, sameDir := similarPlanTodoTitle(task, todo, isHost); todo.DoneAt == nil && similar {
				detail := "Similar task title."
				if sameDir {
					detail = "Similar task title and shared working directory."
				}
				evidence = append(evidence, planParentEvidence{"possible_duplicate", detail})
			}
			if len(evidence) == 0 {
				continue
			}
			candidates[i] = append(candidates[i], planParentCandidate{id, todo.Title, root, evidence})
			for _, check := range []string{id, root} {
				if !seen[check] {
					checkIDs = append(checkIDs, check)
					seen[check] = true
				}
			}
		}
	}
	if len(checkIDs) == 0 {
		return
	}
	visible, err := s.todoVerdictsReadFor(ctx, checkIDs, nil, nil, func(policy TrackPolicy) bool {
		return policy.DenyMainRead
	})
	if err != nil {
		return
	}
	priority := map[string]int{"source_task": 0, "repository_link": 1, "possible_duplicate": 2}
	for i, matches := range candidates {
		slices.SortStableFunc(matches, func(a, b planParentCandidate) int {
			return priority[a.Evidence[0].Kind] - priority[b.Evidence[0].Kind]
		})
		roots := map[string]bool{}
		for _, match := range matches {
			root := match.SuggestedPartOf
			if visible[match.TodoID] != todoShown || visible[root] != todoShown || roots[root] {
				continue
			}
			result[i].ParentCandidates = append(result[i].ParentCandidates, match)
			roots[root] = true
			if len(result[i].ParentCandidates) == 4 {
				break
			}
		}
		result[i].ConfirmParent = len(result[i].ParentCandidates) > 0
	}
}

func planParentRoot(book map[string]Todo, todo Todo) string {
	for hops := 0; hops < len(book); hops++ {
		if todo.PartOf == "" {
			return todo.ID
		}
		todo = book[todo.PartOf]
		if todo.ID == "" {
			return ""
		}
	}
	return ""
}
