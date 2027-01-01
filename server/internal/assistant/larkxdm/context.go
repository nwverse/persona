package larkxdm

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
	contextFileMax  = 8192
	contextTotalMax = 24576
	mainSummaryMax  = 12000
	memoryIndexFile = "MEMORY.md"
)

// readProjectSummaries reads only exact summary paths selected by the owner. It never searches the KB or opens chat
// logs. The lexical checks are followed by symlink containment and a regular-file check; missing data is an error,
// never permission to search more widely.
func readProjectSummaries(root, kind string, slugs []string) ([]prompts.LarkxDMGuestSource, error) {
	return readProjectSummariesWithDecoder(root, kind, slugs, nil)
}

func readProjectSummariesWithDecoder(root, kind string, slugs []string, decode func(path string, raw []byte) ([]byte, error)) ([]prompts.LarkxDMGuestSource, error) {
	if kind != "projects" && kind != "topics" {
		return nil, fmt.Errorf("invalid summary kind")
	}
	var out []prompts.LarkxDMGuestSource
	total := 0
	for _, slug := range slugs {
		slug = strings.TrimSpace(slug)
		if !validSlug(slug) {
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
		if decode != nil {
			decoded, decErr := decode(path, b)
			if decErr != nil {
				return nil, fmt.Errorf("selected %s summary is unavailable", kind)
			}
			b = decoded
		}
		if !isReadableSummaryMarkdown(b) {
			return nil, fmt.Errorf("selected %s summary is unreadable or sealed", kind)
		}
		text, n := clipText(string(b), contextFileMax, total)
		if n == 0 && total >= contextTotalMax {
			break
		}
		total += n
		out = append(out, prompts.LarkxDMGuestSource{ID: kind + "/" + slug, Text: text})
		if total >= contextTotalMax {
			break
		}
	}
	return out, nil
}

// isReadableSummaryMarkdown rejects binary or non-UTF-8 payloads (such as raw sealed envelopes
// read without an active codec decoder) so guest prompts never receive opaque ciphertext.
func isReadableSummaryMarkdown(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, ch := range b {
		if ch == 0 {
			return false
		}
	}
	return true
}

func validSlug(slug string) bool {
	if slug == "" || len(slug) > 200 || slug == "." || slug == ".." || strings.ContainsAny(slug, `/\\`) ||
		strings.ContainsRune(slug, 0) {
		return false
	}
	return true
}

func clipText(text string, fileMax, remaining int) (string, int) {
	text = strings.TrimSpace(text)
	max := min(fileMax, contextTotalMax-remaining)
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

func readMemory(files map[string]string, names []string) []prompts.LarkxDMGuestSource {
	var out []prompts.LarkxDMGuestSource
	total := 0
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || name == memoryIndexFile || !validMemoryName(name) {
			continue
		}
		content, ok := files[name]
		if !ok {
			continue
		}
		text, n := clipText(content, contextFileMax, total)
		if n == 0 {
			break
		}
		total += n
		out = append(out, prompts.LarkxDMGuestSource{ID: "memory/" + name, Text: text})
		if total >= contextTotalMax {
			break
		}
	}
	return out
}

func validMemoryName(name string) bool {
	return len(name) <= 104 && strings.HasSuffix(name, ".md") && !strings.ContainsAny(name, `/\\`) && name != "." && name != ".."
}

func mainSummaries(values []string) []prompts.LarkxDMGuestSource {
	var out []prompts.LarkxDMGuestSource
	total := 0
	for i, value := range values {
		text, n := clipText(value, mainSummaryMax, total)
		if n == 0 {
			break
		}
		total += n
		out = append(out, prompts.LarkxDMGuestSource{ID: fmt.Sprintf("%d", i+1), Text: text})
		if total >= contextTotalMax {
			break
		}
	}
	return out
}

type referenceBundle struct {
	projects  []prompts.LarkxDMGuestSource
	memories  []prompts.LarkxDMGuestSource
	published []prompts.LarkxDMGuestSource
}

func (s *Service) loadReference(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) (referenceBundle, error) {
	root := s.host.KnowledgeDir()
	if root == "" && (len(turn.ProjectSlugs) > 0 || len(turn.TopicSlugs) > 0) {
		return referenceBundle{}, fmt.Errorf("knowledge base unavailable")
	}
	var decode func(path string, raw []byte) ([]byte, error)
	if decoder := s.summaryDecoder; decoder != nil {
		decode = func(path string, raw []byte) ([]byte, error) {
			return decoder.DecodeKnowledgeSummary(ctx, path, raw)
		}
	} else if decoder, ok := s.host.(SummaryDecoder); ok {
		decode = func(path string, raw []byte) ([]byte, error) {
			return decoder.DecodeKnowledgeSummary(ctx, path, raw)
		}
	}
	projects, err := readProjectSummariesWithDecoder(root, "projects", turn.ProjectSlugs, decode)
	if err != nil {
		return referenceBundle{}, err
	}
	topics, err := readProjectSummariesWithDecoder(root, "topics", turn.TopicSlugs, decode)
	if err != nil {
		return referenceBundle{}, err
	}
	bundle := referenceBundle{projects: append(projects, topics...), published: mainSummaries(turn.MainSummaries)}
	if len(turn.MemoryFiles) > 0 {
		files, err := s.host.MemoryContents(ctx, turn.MemoryFiles)
		if err != nil {
			return referenceBundle{}, err
		}
		bundle.memories = readMemory(files, turn.MemoryFiles)
	}
	return bundle, nil
}
