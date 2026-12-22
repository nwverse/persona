//go:build !persona_without_memory_markdown && !persona_core_only

package all

import "github.com/nwverse/persona/server/internal/modapi"

// The node composition supplies the writer. The manager announces its load state to nodes.
type memoryMarkdownModule struct{}

func (memoryMarkdownModule) Info() modapi.Info {
	return modapi.Info{
		ID: "memory-markdown", API: modapi.API, Origin: modapi.OriginBuiltin,
		Title: "Markdown memory", Feature: "module.memory-markdown",
	}
}

func (memoryMarkdownModule) Register(modapi.Host) error { return nil }

func init() { modules = append(modules, memoryMarkdownModule{}) }
