package readmodel

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// RepoGate is the delivery gate of t over the repositories bound to it, nil when nothing gates it.
func RepoGate(t todobook.Todo, bound []repository.TaskRepository) *assistantwire.RepoGate {
	gate := gates.RepoGate(RepoGateInputs(t, bound))
	if gate != nil && gate.State == assistantwire.TodoRepoGateStateMissingPr {
		// Keep the target count and missing_pr state. Without a delivery PR there is no blocker to name.
		gate.BlockingRepo = ""
	}
	return gate
}

// gateRows attaches the delivery gate from the same bindings used by the task list.
func gateRows(list []ListedTodo, bound map[string][]repository.TaskRepository) {
	for i := range list {
		if repos := bound[list[i].ID]; len(repos) > 0 {
			list[i].RepoGate = RepoGate(list[i].Todo, repos)
		}
	}
}

// RepoGateInputs are t's bound repositories as its delivery gate judges them.
func RepoGateInputs(t todobook.Todo, bound []repository.TaskRepository) []gates.Repo {
	// Closeout settles the live gate. Cached PR observations remain available as history.
	if t.DoneAt != nil {
		return nil
	}
	return LinkedRepoGateInputs(bound, pullRequestsSeen(t))
}

func pullRequestsSeen(t todobook.Todo) map[string]stages.TodoPRStatus {
	prByURL := make(map[string]stages.TodoPRStatus, len(t.OtherPRs)+1)
	for _, pr := range t.OtherPRs {
		if key := projection.NormalizeRepoGateURL(pr.URL); key != "" {
			prByURL[key] = pr
		}
	}
	if t.PRStatus != nil {
		if key := projection.NormalizeRepoGateURL(t.PRStatus.URL); key != "" {
			prByURL[key] = *t.PRStatus
		}
	} else if key := projection.NormalizeRepoGateURL(t.PRURL); key != "" {
		if _, exists := prByURL[key]; !exists {
			prByURL[key] = stages.TodoPRStatus{URL: strings.TrimSpace(t.PRURL), State: "open"}
		}
	}
	return prByURL
}

// LinkedRepoGateInputs takes membership from repository links and status from matching observations.
func LinkedRepoGateInputs(bound []repository.TaskRepository, prByURL map[string]stages.TodoPRStatus) []gates.Repo {
	out := make([]gates.Repo, 0, len(bound))
	for _, repo := range bound {
		repoKey := cmp.Or(strings.TrimSpace(repo.SourceSnapshot.Identity.CanonicalURL), strings.TrimSpace(repo.RepoID))
		repoLabel := cmp.Or(strings.TrimSpace(repo.SourceSnapshot.Identity.Path), strings.TrimSpace(repo.DirectoryAlias), repoKey)
		isTarget := len(repo.Links) == 0
		for _, l := range repo.Links {
			if role := strings.TrimSpace(l.Role); role == "" || role == repository.LinkRoleDelivery {
				isTarget = true
				break
			}
		}
		var prs []gates.RepoPR
		if isTarget {
			seenPRs := map[string]bool{}
			for _, l := range repo.Links {
				if strings.TrimSpace(l.Role) == repository.LinkRoleReference || l.Kind != "pull_request" {
					continue
				}
				key := projection.NormalizeRepoGateURL(l.CanonicalURL)
				if key == "" || seenPRs[key] {
					continue
				}
				seenPRs[key] = true
				if obs, ok := prByURL[key]; ok {
					prs = append(prs, gates.RepoPR{URL: cmp.Or(strings.TrimSpace(obs.URL), strings.TrimSpace(l.CanonicalURL)),
						State: obs.State, Draft: obs.Draft, Review: obs.Review, Checks: obs.Checks, Conflicts: obs.Conflicts})
				} else {
					prs = append(prs, gates.RepoPR{URL: l.CanonicalURL, State: "open"})
				}
			}
		}
		out = append(out, gates.Repo{RepoKey: repoKey, RepoLabel: repoLabel, IsTarget: isTarget, PRs: prs})
	}
	return out
}
