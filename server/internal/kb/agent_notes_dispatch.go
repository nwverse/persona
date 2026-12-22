package kb

import (
	"context"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"gopkg.in/yaml.v3"
)

type agentNoteScope struct {
	Always bool     `yaml:"always"`
	Repos  []string `yaml:"repos"`
	Dirs   []string `yaml:"dirs"`
}

// AgentNotesRecallScope is the authority snapshot for a linked worker. A
// worker may query a published note when it belongs to the task project, is
// explicitly always shared, or matches the task's repository/directory.
type AgentNotesRecallScope struct {
	project  string
	repo     string
	cwd      string
	home     string
	homeReal string
}

func NewAgentNotesRecallScope(project, repo, cwd, home, homeReal string) AgentNotesRecallScope {
	return AgentNotesRecallScope{project: strings.TrimSpace(project), repo: repo, cwd: cwd, home: home, homeReal: homeReal}
}

const (
	alwaysAgentNote = iota
	workAgentNote
	projectAgentNote
	unmatchedAgentNote
)

func (s AgentNotesRecallScope) priority(kind, slug string, scope agentNoteScope, named []string) int {
	switch {
	case scope.Always:
		return alwaysAgentNote
	case scope.matchesRepo(s.repo) || proto.DirPatternMatchedOn(s.cwd, s.home, s.homeReal, scope.Dirs) != "":
		return workAgentNote
	case kind == KindProject && slug == s.project || slices.Contains(named, slug):
		return projectAgentNote
	default:
		return unmatchedAgentNote
	}
}

func parseAgentNote(note string) (agentNoteScope, string) {
	first, rest, _ := strings.Cut(strings.TrimPrefix(note, "\ufeff"), "\n")
	if strings.TrimSuffix(first, "\r") != "---" {
		return agentNoteScope{}, note
	}
	header := rest
	for rest != "" {
		line, next, _ := strings.Cut(rest, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			var front struct {
				Scope agentNoteScope `yaml:"agent_notes"`
			}
			if yaml.Unmarshal([]byte(header[:len(header)-len(rest)]), &front) != nil {
				return agentNoteScope{}, next
			}
			return front.Scope, next
		}
		rest = next
	}
	return agentNoteScope{}, note
}

func agentNoteTitle(slug, text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if title, ok := strings.CutPrefix(first, "# "); ok {
		if title = strings.TrimSpace(title); title != "" {
			return title
		}
	}
	return slug
}

// AgentNotesForDispatch selects published notes in priority order, using path order within each priority. project is
// the task's knowledge-base project slug ("" for none): its project note counts as named, so a task filed under a
// project gets that project's rules in full without the planner repeating the slug in agent_notes.
func AgentNotesForDispatch(ctx context.Context, archive, repo, cwd, home, homeReal, project string, named []string, budget int) (full, index []prompts.AgentNote, omitted int) {
	return SelectAgentNotesForDispatch(ctx, archive, NewAgentNotesRecallScope(project, repo, cwd, home, homeReal), named, budget, true)
}

func SelectAgentNotesForDispatch(ctx context.Context, archive string, worker AgentNotesRecallScope, named []string, budget int, indexUnmatched bool) (full, index []prompts.AgentNote, omitted int) {
	root, err := os.OpenRoot(archive)
	if err != nil {
		return nil, nil, 0
	}
	defer root.Close()
	var groups [unmatchedAgentNote + 1][]prompts.AgentNote
	for _, kind := range []string{KindProject, KindTopic} {
		category, err := openAgentNoteDir(root, kind)
		if err != nil {
			continue
		}
		entries, _ := fs.ReadDir(category.FS(), ".")
		for _, entry := range entries {
			if ctx.Err() != nil {
				category.Close()
				return nil, nil, 0
			}
			slug := entry.Name()
			if !entry.IsDir() || !agentNoteID(slug) {
				continue
			}
			note, err := readAgentNoteIn(category, slug)
			if err != nil {
				continue
			}
			scope, body := parseAgentNote(note)
			priority := worker.priority(kind, slug, scope, named)
			if priority != unmatchedAgentNote || indexUnmatched {
				groups[priority] = append(groups[priority], prompts.AgentNote{Path: kind + "/" + slug + "/" + agentNoteFile, Title: agentNoteTitle(slug, body), Text: body})
			}
		}
		category.Close()
	}
	left := budget
	seenRules := make(map[string]bool)
	for priority, group := range groups {
		for _, note := range group {
			if key := strings.TrimSpace(note.Text); key != "" {
				if seenRules[key] {
					continue
				}
				seenRules[key] = true
			}
			// Charge the per-note heading and separators as well as the original Markdown body.
			size := len(note.Path) + len(note.Text) + len("### \n\n\n\n")
			if priority != unmatchedAgentNote && size <= left {
				full = append(full, note)
				left -= size
				continue
			}
			note.Text = ""
			index = append(index, note)
			if priority != unmatchedAgentNote {
				omitted++
			}
		}
	}
	slices.SortFunc(index, func(a, b prompts.AgentNote) int { return strings.Compare(a.Path, b.Path) })
	return
}

func (s agentNoteScope) matchesRepo(repo string) bool {
	host, path, ok := strings.Cut(repo, "/")
	if !ok || strings.ContainsAny(host, "@") {
		return false
	}
	return slices.Contains(s.Repos, repo) || slices.Contains(s.Repos, path)
}

// SearchAgentNotesForRecall applies the worker's verified project and
// repository scope before counting matches against the search limit.
func SearchAgentNotesForRecall(ctx context.Context, archive, query string, scope AgentNotesRecallScope) (paths []string, truncated bool, err error) {
	return SearchScopedAgentNotes(ctx, archive, "", query, scope)
}

func SearchScopedAgentNotes(ctx context.Context, archive, category, query string, scope AgentNotesRecallScope) ([]string, bool, error) {
	result, err := searchAgentNotes(ctx, archive, category, query, &scope)
	return result.paths, result.truncated, err
}

// AgentNoteVisibleForRecall checks one stable published path against the
// worker's verified coordinates. Invalid or unreadable notes fail closed.
func AgentNoteVisibleForRecall(archive, path string, scope AgentNotesRecallScope) bool {
	_, err := ReadAgentNoteForRecall(archive, path, scope)
	return err == nil
}

// ReadAgentNoteForRecall authorizes and returns a single published snapshot.
func ReadAgentNoteForRecall(archive, path string, scope AgentNotesRecallScope) (string, error) {
	note, err := ReadAgentNote(archive, path)
	if err != nil {
		return "", err
	}
	parts := strings.Split(path, "/") // ReadAgentNote validated the path.
	meta, _ := parseAgentNote(note)
	if scope.priority(parts[0], parts[1], meta, nil) == unmatchedAgentNote {
		return "", errAgentNote
	}
	return note, nil
}
