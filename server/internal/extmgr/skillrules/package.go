// Package skillrules resolves operating instructions against a package's effective contributions.
//
//persona:layer library
package skillrules

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
)

// Files reads regular package files under the same per-extension limit as program skills.
func Files(root string, remaining int) (map[string][]byte, int, error) {
	files := map[string][]byte{}
	total := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += len(b)
		if total > remaining {
			return fs.ErrInvalid
		}
		rel, _ := filepath.Rel(root, path)
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	return files, total, err
}

// Source keeps the requirement and packaged paths without retaining program bytes.
type Source struct {
	rule   assistantwire.SkillRule
	plugin string
	paths  map[string]bool
}

func Read(id, skill string, files map[string][]byte) *Source {
	rule, _ := assistantskills.OperatingRule(id, files["SKILL.md"])
	if rule == nil {
		return nil
	}
	src := &Source{rule: *rule, plugin: id, paths: map[string]bool{}}
	for path := range files {
		src.paths[skill+"/"+path] = true
	}
	return src
}

// Resolve checks the effective manifest on every preparation, including
// digest-only sends. Memory sources must stay behind the memory filter.
func (src *Source) Resolve(p *extension.Extension) *assistantwire.SkillRule {
	if src == nil || src.plugin != p.Record.ID || !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || extension.DeclaresMemorySources(p) {
		return nil
	}
	rule := src.rule
	if rule.Tool != "" {
		if slices.ContainsFunc(p.Manifest.MCPTools(), func(t extension.MCPToolItem) bool { return string(t.ID) == rule.Tool }) {
			return &rule
		}
		return nil
	}
	for _, gate := range Gates(p) {
		if gate.Command == rule.Command && src.paths[gate.Script] {
			rule.Connector = gate.Connector
			if gate.Tool != nil {
				rule.GateTool = gate.Tool.Name
			}
			return &rule
		}
	}
	return nil
}

// Gates lists commands declared in the effective package.
func Gates(p *extension.Extension) []*extension.GateFile {
	var gates []*extension.GateFile
	for _, a := range p.Manifest.Assistants() {
		if a.Gate == "" || p.Dir == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(p.Dir, filepath.FromSlash(a.Gate)))
		if err != nil {
			continue
		}
		if gate, err := extension.ParseGate(raw); err == nil {
			gates = append(gates, gate)
		}
	}
	return gates
}
