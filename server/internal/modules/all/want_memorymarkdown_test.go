//go:build !persona_without_memory_markdown && !persona_core_only

package all

func init() { wantModules = append(wantModules, "memory-markdown") }
