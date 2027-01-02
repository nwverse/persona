package assistantskills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
)

// OperatingRule extracts one expressly shared section. Everything outside the
// delimiters stays in the skill, including front matter and reference material.
// Bind the package id in the source so copying a skill cannot transfer a grant.
func OperatingRule(plugin string, md []byte) (*assistantwire.SkillRule, string) {
	const begin, end = "<!-- persona:shared ", "<!-- /persona:shared -->"
	if !bytes.Contains(md, []byte(begin)) || !utf8.Valid(md) {
		return nil, ""
	}
	text := strings.ReplaceAll(string(md), "\r\n", "\n")
	if strings.Count(text, begin) != 1 || strings.Count(text, end) != 1 {
		return nil, ""
	}
	before, rest, _ := strings.Cut(text, begin)
	header, rest, opened := strings.Cut(rest, " -->\n")
	body, after, closed := strings.Cut(rest, end)
	if !opened || !closed || before != "" && !strings.HasSuffix(before, "\n") ||
		after != "" && !strings.HasPrefix(after, "\n") || !strings.HasSuffix(body, "\n") {
		return nil, ""
	}
	owner, requirement, ok := strings.Cut(header, " ")
	kind, name, _ := strings.Cut(requirement, ":")
	body = strings.TrimSpace(body)
	if !ok || owner != plugin || owner == "" || name == "" || strings.ContainsAny(name, " \t\n\r") ||
		len(body) == 0 || len(body) > 2048 || strings.Contains(body, "<!--") || strings.Contains(strings.ToLower(body), "persona-context") ||
		strings.IndexFunc(body, func(r rune) bool {
			return r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
		}) >= 0 {
		return nil, ""
	}
	sum := sha256.Sum256(md)
	rule := &assistantwire.SkillRule{Source: hex.EncodeToString(sum[:])}
	switch kind {
	case "tool":
		rule.Tool = name
	case "gate":
		rule.Command = name
	default:
		return nil, ""
	}
	return rule, body
}

// WorkspaceSections is evaluated after both runtime trees have been synced.
// Never read the user's winning link or trust a surviving stamp on edited files.
func WorkspaceSections(dir, lang string, skills []PluginSkill, approved map[string]string) string {
	var out strings.Builder
	for _, s := range skills {
		hash := approved[s.Name]
		if hash == "" || !validPluginSkillName(s.Name) || !validStampField(s.Plugin) ||
			(reserved(s.Name) && !grantTaken(s)) {
			continue
		}
		body := managedExcerpt(dir, ".claude", s, hash)
		if body == "" || managedExcerpt(dir, ".agents", s, hash) != body {
			continue
		}
		section := prompts.RenderExtensionSection(prompts.ExtensionSection{
			Lang: lang, Extension: s.Plugin, Section: "operating", Name: s.Plugin, Body: body,
		})
		if out.Len()+len(section)+2 <= 8<<10 {
			out.WriteString("\n\n")
			out.WriteString(section)
		}
	}
	return out.String()
}

func managedExcerpt(dir, runtime string, s PluginSkill, hash string) string {
	root := filepath.Join(dir, runtime)
	skills := filepath.Join(root, "skills")
	at := filepath.Join(skills, s.Name)
	if !isCopy(root) || !isCopy(skills) {
		return ""
	}
	if stamp, ok := readPluginStamp(at); !ok || stamp != s.Plugin+" "+s.Digest {
		return ""
	}
	files, ok := copyFiles(at)
	if !ok {
		return ""
	}
	if len(s.Programs) > 0 {
		if ProgramSkillDigest(files) != s.Digest {
			return ""
		}
	} else if SkillDigest(files) != s.Digest {
		return ""
	}
	rule, body := OperatingRule(s.Plugin, files["SKILL.md"])
	if rule == nil || rule.Source != hash {
		return ""
	}
	return body
}

// AppendWorkspaceSections adds the same validated excerpts to the selected
// instructions and the complete fallbacks without enabling absent variants.
func AppendWorkspaceSections(dir string, workspace nodeproto.WorkspaceInstructions, skills []PluginSkill, pins assistantwire.PinnedSkillSelection, selection Selection, variants ...*string) string {
	pinned, _ := PinnedSection(pins, selection)
	shared := WorkspaceSections(dir, workspace.WorkspaceLanguage, skills, workspace.WorkspaceRules)
	sections := workspace.WorkspaceBaseline + shared + pinned
	for _, v := range variants {
		if *v != "" {
			*v += sections
		}
	}
	return shared
}
