package nodekit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

var (
	zshNotFound  = lazyre.New(`command not found: (\S+)`)
	bashNotFound = lazyre.New(`([^\s:]+): command not found`)
)

// MissingFrom classifies a failed Claude/launcher start from stderr lines.
func MissingFrom(launcher string, lines []string, notFound bool, parseMiss func(string) (string, bool)) string {
	for _, l := range lines {
		if strings.Contains(l, "claude not found in PATH") {
			return proto.CodeClaudeMissing
		}
	}
	code, other := "", false
	for _, l := range lines {
		word := ""
		if parseMiss != nil {
			if w, ok := parseMiss(l); ok {
				word = w
			}
		}
		if word == "" {
			if m := zshNotFound.FindStringSubmatch(l); m != nil {
				word = m[1]
			} else if m := bashNotFound.FindStringSubmatch(l); m != nil {
				word = m[1]
			}
		}
		switch {
		case word == "":
		case filepath.Base(word) == "claude":
			code = proto.CodeClaudeMissing
		case launcher != "" && word == launcher:
			code = proto.CodeLauncherMissing
		default:
			other = true
		}
	}
	switch {
	case code != "":
		return code
	case !notFound || other:
		return ""
	case launcher == "" || launcher == "claude":
		return proto.CodeClaudeMissing
	}
	return proto.CodeLauncherMissing
}

// ClaudeShellBuiltins expands Bash to PowerShell,Bash on Windows.
func ClaudeShellBuiltins(goos, tools string) string {
	if goos != "windows" {
		return tools
	}
	names := strings.Split(tools, ",")
	for i, name := range names {
		if name == "Bash" {
			names[i] = "PowerShell,Bash"
		}
	}
	return strings.Join(names, ",")
}

// GuestSettingArgs returns Claude --setting-sources for guest conversations.
func GuestSettingArgs() []string { return []string{"--setting-sources", "project"} }

// ApplyGuestIsolation adds claudeMdExcludes and CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 to s.
func ApplyGuestIsolation(s map[string]any, cwd, home, configDir string, realPath func(string) string, extraConfigDirs ...string) {
	s["claudeMdExcludes"] = assistant.ClaudeMdExcludeFiles(cwd, home, configDir, realPath, extraConfigDirs...)
	env, _ := s["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	s["env"] = env
}

// KeepGuestSettings copies allowlisted auth/env/model keys from from into s, merging env by name.
func KeepGuestSettings(s, from map[string]any) {
	for _, k := range assistant.GuestSettingsKeys {
		v, ok := from[k]
		if !ok {
			continue
		}
		if env, isEnv := v.(map[string]any); isEnv && k == "env" {
			merged, _ := s["env"].(map[string]any)
			if merged == nil {
				merged = map[string]any{}
			}
			for name, value := range env {
				merged[name] = value
			}
			v = merged
		}
		s[k] = v
	}
}

// ApplyAssistantSettingsDefaults disables unused dev plugins and bundled skills in assistant --settings.
func ApplyAssistantSettingsDefaults(s, env map[string]any, direct bool) {
	if !direct {
		env["CLAUDE_CODE_DISABLE_BUNDLED_SKILLS"] = "1"
	}
	plugins, _ := s["enabledPlugins"].(map[string]any)
	if plugins == nil {
		plugins = map[string]any{}
	}
	for _, name := range []string{
		"feature-dev@claude-plugins-official", "frontend-design@claude-plugins-official",
		"mattpocock-skills@claude-plugins-official", "gopls-lsp@claude-plugins-official",
		"context7@claude-plugins-official", "claude-hud@claude-hud",
	} {
		plugins[name] = false
	}
	s["enabledPlugins"] = plugins
	overrides, _ := s["skillOverrides"].(map[string]any)
	if overrides == nil {
		overrides = map[string]any{}
	}
	if !direct {
		for _, name := range []string{"design", "doctor", "plugin-authoring", "ui-ux-pro-max"} {
			overrides[name] = "off"
		}
	}
	s["skillOverrides"] = overrides
}

// MemoryTools returns the schema definitions for memory_read and memory_write.
func MemoryTools(readName, writeName string) []proto.Tool {
	return []proto.Tool{
		{
			Name:        readName,
			Description: "Read a markdown note from the assistant's shared memory directory (for example MEMORY.md). Returns empty content when the memory directory or note does not exist yet.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Filename in the memory directory, ending in .md (no path separators)."}},"required":["name"],"additionalProperties":false}`),
		},
		{
			Name:        writeName,
			Description: "Create or overwrite a markdown note in the assistant's shared memory directory. Refused in plan mode.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Filename in the memory directory, ending in .md (no path separators)."},"content":{"type":"string","description":"Markdown content to write (at most 64 KiB)."}},"required":["name","content"],"additionalProperties":false}`),
		},
	}
}

// ParseMemoryToolArgs decodes and validates memory_read / memory_write arguments.
func ParseMemoryToolArgs(tool, writeName string, raw json.RawMessage, maxBytes int, validName func(string) bool, planMode bool) (name string, content *string, errMsg string) {
	var args struct {
		Name    string  `json:"name"`
		Content *string `json:"content"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", nil, "Invalid memory tool arguments: " + err.Error()
	}
	if dec.More() {
		return "", nil, "Invalid memory tool arguments: unexpected trailing data"
	}
	if !validName(args.Name) {
		return "", nil, "Invalid memory filename: must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\\.md$"
	}
	if tool == writeName {
		if args.Content == nil {
			return "", nil, "memory_write requires content"
		}
		if len(*args.Content) > maxBytes {
			return "", nil, fmt.Sprintf("Memory note exceeds %d bytes", maxBytes)
		}
		if planMode {
			return "", nil, "memory_write is refused in plan permission mode"
		}
	} else if args.Content != nil {
		return "", nil, "memory_read does not accept content"
	}
	return args.Name, args.Content, ""
}
