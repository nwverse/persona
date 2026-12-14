package assistant

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	larkxDMContextFileMax  = 8192
	larkxDMContextTotalMax = 24576
	larkxDMMainSummaryMax  = 12000
	larkxDMMemoryIndexFile = "MEMORY.md"
)

// larkxDMContext reads only exact summary paths selected by the owner. It never searches the KB or opens chat logs.
// The root and slug checks are deliberately lexical and are followed by a regular-file check; a missing file is an
// error, not permission to search more widely.
func readLarkxDMProjectSummaries(root, kind string, slugs []string) ([]prompts.LarkxDMGuestSource, error) {
	if kind != "projects" && kind != "topics" {
		return nil, fmt.Errorf("invalid summary kind")
	}
	var out []prompts.LarkxDMGuestSource
	total := 0
	for _, slug := range slugs {
		slug = strings.TrimSpace(slug)
		if !validLarkxDMSlug(slug) {
			return nil, fmt.Errorf("invalid selected %s id", kind)
		}
		path := filepath.Join(root, kind, slug, "summary.md")
		rel, err := filepath.Rel(filepath.Join(root, kind), path)
		if err != nil || rel != filepath.Join(slug, "summary.md") {
			return nil, fmt.Errorf("invalid selected %s path", kind)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("selected %s summary is unavailable", kind)
		}
		resolvedRoot, rootErr := filepath.EvalSymlinks(filepath.Join(root, kind))
		resolvedPath, pathErr := filepath.EvalSymlinks(path)
		if rootErr != nil || pathErr != nil {
			return nil, fmt.Errorf("selected %s summary is unavailable", kind)
		}
		relResolved, err := filepath.Rel(resolvedRoot, resolvedPath)
		if err != nil || relResolved != filepath.Join(slug, "summary.md") {
			return nil, fmt.Errorf("selected %s summary escapes its project directory", kind)
		}
		info, err := os.Stat(resolvedPath)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("selected %s summary is not a regular file", kind)
		}
		text, n := clipLarkxDMText(string(b), larkxDMContextFileMax, total)
		if n == 0 && total >= larkxDMContextTotalMax {
			break
		}
		total += n
		out = append(out, prompts.LarkxDMGuestSource{ID: kind + "/" + slug, Text: text})
		if total >= larkxDMContextTotalMax {
			break
		}
	}
	return out, nil
}

func validLarkxDMSlug(slug string) bool {
	if slug == "" || len(slug) > 200 || slug == "." || slug == ".." || strings.ContainsAny(slug, `/\\`) ||
		strings.ContainsRune(slug, 0) {
		return false
	}
	return true
}

func clipLarkxDMText(text string, fileMax, remaining int) (string, int) {
	text = strings.TrimSpace(text)
	max := min(fileMax, larkxDMContextTotalMax-remaining)
	if max <= 0 {
		return "", 0
	}
	if len(text) > max {
		text = text[:max]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		text += "\n…[truncated]"
	}
	return text, len(text)
}

// larkxDMMemoryFile decodes only the name and text from the node's scoped memory list.
type larkxDMMemoryFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// readLarkxDMMemory uses the node's list result but returns only explicitly named entries. MEMORY.md is never eligible.
func readLarkxDMMemory(files []larkxDMMemoryFile, names []string) []prompts.LarkxDMGuestSource {
	allowed := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name != "" && name != larkxDMMemoryIndexFile && validLarkxDMMemoryName(name) {
			allowed[name] = true
		}
	}
	var out []prompts.LarkxDMGuestSource
	total := 0
	for _, f := range files {
		if !allowed[f.Name] || f.Name == larkxDMMemoryIndexFile {
			continue
		}
		text, n := clipLarkxDMText(f.Content, larkxDMContextFileMax, total)
		if n == 0 {
			break
		}
		total += n
		out = append(out, prompts.LarkxDMGuestSource{ID: "memory/" + f.Name, Text: text})
		if total >= larkxDMContextTotalMax {
			break
		}
	}
	return out
}

func validLarkxDMMemoryName(name string) bool {
	return len(name) <= 104 && strings.HasSuffix(name, ".md") && !strings.ContainsAny(name, `/\\`) && name != "." && name != ".."
}

func larkxDMMainSummaries(values []string) []prompts.LarkxDMGuestSource {
	var out []prompts.LarkxDMGuestSource
	total := 0
	for i, value := range values {
		text, n := clipLarkxDMText(value, larkxDMMainSummaryMax, total)
		if n == 0 {
			break
		}
		total += n
		out = append(out, prompts.LarkxDMGuestSource{ID: fmt.Sprintf("%d", i+1), Text: text})
		if total >= larkxDMContextTotalMax {
			break
		}
	}
	return out
}

// larkxDMReferenceBundle is everything the manager may inject. It has no conversation ids or retrieval cursors.
type larkxDMReferenceBundle struct {
	Projects  []prompts.LarkxDMGuestSource
	Memories  []prompts.LarkxDMGuestSource
	Published []prompts.LarkxDMGuestSource
}

func (s *Service) loadLarkxDMReference(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) (larkxDMReferenceBundle, error) {
	root := s.knowledge.Dir()
	if root == "" && (len(turn.ProjectSlugs) > 0 || len(turn.TopicSlugs) > 0) {
		return larkxDMReferenceBundle{}, fmt.Errorf("knowledge base unavailable")
	}
	projects, err := readLarkxDMProjectSummaries(root, "projects", turn.ProjectSlugs)
	if err != nil {
		return larkxDMReferenceBundle{}, err
	}
	topics, err := readLarkxDMProjectSummaries(root, "topics", turn.TopicSlugs)
	if err != nil {
		return larkxDMReferenceBundle{}, err
	}
	bundle := larkxDMReferenceBundle{Projects: append(projects, topics...), Published: larkxDMMainSummaries(turn.MainSummaries)}
	if len(turn.MemoryFiles) > 0 {
		var res struct {
			Files []larkxDMMemoryFile `json:"files"`
		}
		if err := s.memory(ctx, map[string]any{"op": "list", "names": turn.MemoryFiles}, &res); err != nil {
			return larkxDMReferenceBundle{}, err
		}
		bundle.Memories = readLarkxDMMemory(res.Files, turn.MemoryFiles)
		// A selected file that is absent or unreadable is not replaced with another file, but it is also not fatal to
		// the whole turn: the prompt simply lacks it. Callers log only the count, never file contents.
	}
	return bundle, nil
}
