package inboxlink

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// Match is the one open task an item's links or numbers name, by the address that named it.
type Match struct{ todoID, url, kind string }

// Named are the task, the address that named it and the kind of that address.
func (m Match) Named() (todoID, url, kind string) { return m.todoID, m.url, m.kind }

// RepoNumber is a repository's number an item names (owner/repo#N), with the address it came from when one is known.
type RepoNumber struct{ repoNum, url, kind string }

// Numbers are the numbers of an item's PRs and issues, then those its text names bare, each once.
func Numbers(prs, issues, bare []string) (out []RepoNumber) {
	seen := map[string]bool{}
	add := func(n RepoNumber) {
		if n.repoNum != "" && !seen[n.repoNum] {
			seen[n.repoNum] = true
			out = append(out, n)
		}
	}
	for _, u := range prs {
		add(RepoNumber{taskapp.GitHubCanonicalRepoNum(u), u, "pull_request"})
	}
	for _, u := range issues {
		add(RepoNumber{taskapp.GitHubCanonicalRepoNum(u), u, "issue"})
	}
	for _, n := range bare {
		add(RepoNumber{repoNum: n})
	}
	return out
}

// ByLink finds the task that urls name in table, which has the ids of the tasks by address. Several tasks are ambiguous.
// A match of the kind "link" takes the kind of the address when that is a PR's or an issue's.
func ByLink(urls []string, table map[string][]string, kind string) (m Match, found, ambiguous bool) {
	matches := map[string]Match{} // by task, the first address that names it
	for _, u := range urls {
		for _, id := range table[u] {
			if _, ok := matches[id]; !ok {
				matches[id] = Match{todoID: id, url: u, kind: kind}
			}
		}
	}
	m, found, ambiguous = only(matches)
	if found && kind == "link" {
		if _, of, ok := taskapp.NormalizeTaskLinkURL(m.url); ok {
			m.kind = of
		}
	}
	return m, found, ambiguous
}

// ByNumber finds the task that numbers name in table, which has the ids of the tasks by number. GitHub numbers its PRs and
// issues together: a number keeps the address and kind it came with, and a bare one gets those of kind.
func ByNumber(numbers []RepoNumber, table map[string][]string, kind string) (m Match, found, ambiguous bool) {
	matches := map[string]Match{}
	seg := "issues"
	if kind == "pull_request" {
		seg = "pull"
	}
	for _, n := range numbers {
		if n.url == "" {
			repo, num, ok := strings.Cut(n.repoNum, "#")
			if !ok || repo == "" {
				continue
			}
			v, err := strconv.ParseUint(num, 10, 64)
			if err != nil || v == 0 {
				continue
			}
			n.url, n.kind = fmt.Sprintf("https://github.com/%s/%s/%d", repo, seg, v), kind
		}
		for _, id := range table[n.repoNum] {
			if _, ok := matches[id]; !ok {
				matches[id] = Match{todoID: id, url: n.url, kind: n.kind}
			}
		}
	}
	return only(matches)
}

func only(matches map[string]Match) (m Match, found, ambiguous bool) {
	if len(matches) != 1 {
		return Match{}, false, len(matches) > 1
	}
	for _, m = range matches {
	}
	return m, true, false
}
