// Memory-tool core: the shared assistant memory read/write tool and its
// symlink-safe target resolution. The node root owns session state and the
// memory directory merge owner; this package holds the validation and file
// workflow behind narrow ports. The tool is a generic assistant capability
// shared by every agent runtime.
package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/assistant/memory"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// MemoryReadTool and MemoryWriteTool are the two memory MCP tool names.
const (
	MemoryReadTool  = "memory_read"
	MemoryWriteTool = "memory_write"
	// MemoryToolMaxBytes bounds a single memory note read or write.
	MemoryToolMaxBytes = 64 * 1024
)

// MemorySessionDeps is the session-eligibility view SessionAllowsMemoryTools needs.
type MemorySessionDeps interface {
	OriginInbox(session string) bool
	IsVisitor(session string) bool
	IsGuest(session string) bool
	RecordedCwd(session string) string
	AutoMemoryOff() bool
}

// MemoryToolDeps is the node-owned state AssistantMemoryTool needs. The memory
// owner keeps its serialization mutex private and exposes only WithMemoryDir to
// run the file workflow against the merged directory atomically.
type MemoryToolDeps interface {
	MemorySessionDeps
	Mode(session string) string
	WithMemoryDir(cwd string, fn func(dir string))
}

// IsMemoryTool reports whether name is one of the shared memory tools.
func IsMemoryTool(name string) bool {
	return name == MemoryReadTool || name == MemoryWriteTool
}

// OneMemory reports whether cwd is an assistant's own directory whose memory
// is shared by every profile, rather than a space's directory.
func OneMemory(cwd string) bool {
	return memory.OneMemory(cwd)
}

// SessionAllowsMemoryTools reports whether session may use the shared memory
// tools and returns the resolved assistant workspace cwd.
func SessionAllowsMemoryTools(d MemorySessionDeps, session string) (string, bool) {
	if session == "" || d.OriginInbox(session) || d.IsVisitor(session) {
		return "", false
	}
	if d.IsGuest(session) {
		return "", false
	}
	cwd := d.RecordedCwd(session)
	if cwd == "" || !identity.IsAssistantDir(filepath.Clean(cwd)) || (OneMemory(cwd) && d.AutoMemoryOff()) {
		return "", false
	}
	return cwd, true
}

// MemoryTools returns the memory tool schemas served to assistant runtimes.
func MemoryTools() []proto.Tool {
	return []proto.Tool{
		{
			Name:        MemoryReadTool,
			Description: "Read a markdown note from the assistant's shared memory directory (for example MEMORY.md). Returns empty content when the memory directory or note does not exist yet.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Filename in the memory directory, ending in .md (no path separators)."}},"required":["name"],"additionalProperties":false}`),
		},
		{
			Name:        MemoryWriteTool,
			Description: "Create or overwrite a markdown note in the assistant's shared memory directory. Refused in plan mode.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Filename in the memory directory, ending in .md (no path separators)."},"content":{"type":"string","description":"Markdown content to write (at most 64 KiB)."}},"required":["name","content"],"additionalProperties":false}`),
		},
	}
}

// AssistantMemoryTool validates and executes a memory tool call. File work
// runs inside WithMemoryDir under the memory owner's private mutex.
func AssistantMemoryTool(d MemoryToolDeps, tool, session string, raw json.RawMessage) proto.ToolResult {
	if session == "" {
		return proto.TextResult("Memory tools require an assistant session", true)
	}
	if d.IsGuest(session) {
		return proto.TextResult("Memory tools are not available in guest sessions", true)
	}
	if d.IsVisitor(session) {
		return proto.TextResult("Memory tools are not available in visitor sessions", true)
	}
	if d.OriginInbox(session) {
		return proto.TextResult(hooks.InboxMemoryWriteRefusal, true)
	}
	cwd, ok := SessionAllowsMemoryTools(d, session)
	if !ok {
		return proto.TextResult("Memory tools are available only in the assistant workspace", true)
	}

	var args struct {
		Name    string  `json:"name"`
		Content *string `json:"content"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return proto.TextResult("Invalid memory tool arguments: "+err.Error(), true)
	}
	if dec.More() {
		return proto.TextResult("Invalid memory tool arguments: unexpected trailing data", true)
	}
	if !memory.ValidName(args.Name) {
		return proto.TextResult("Invalid memory filename: must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\\.md$", true)
	}

	if tool == MemoryWriteTool {
		if args.Content == nil {
			return proto.TextResult("memory_write requires content", true)
		}
		if len(*args.Content) > MemoryToolMaxBytes {
			return proto.TextResult(fmt.Sprintf("Memory note exceeds %d bytes", MemoryToolMaxBytes), true)
		}
		if mode := d.Mode(session); mode == proto.ModePlan {
			return proto.TextResult("memory_write is refused in plan permission mode", true)
		}
	} else if args.Content != nil {
		return proto.TextResult("memory_read does not accept content", true)
	}

	var result proto.ToolResult
	d.WithMemoryDir(cwd, func(dir string) {
		result = runMemoryToolInDir(dir, tool, args.Name, args.Content)
	})
	return result
}

// runMemoryToolInDir executes a validated memory read or write inside dir.
func runMemoryToolInDir(dir, tool, name string, content *string) proto.ToolResult {
	if dir == "" {
		return proto.TextResult("Assistant memory directory is unavailable", true)
	}

	if tool == MemoryReadTool {
		resolvedDir, _, lstatInfo, err := ResolveMemoryTarget(dir, name, false)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return proto.TextResult("", false)
			}
			return proto.TextResult("Cannot read memory file: "+err.Error(), true)
		}
		root, err := os.OpenRoot(resolvedDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return proto.TextResult("", false)
			}
			return proto.TextResult("Cannot open memory directory: "+err.Error(), true)
		}
		defer root.Close()
		f, err := localpath.OpenNoBlockInRoot(root, name)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return proto.TextResult("", false)
			}
			return proto.TextResult("Cannot read memory file: "+err.Error(), true)
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil {
			return proto.TextResult("Cannot read memory file: "+err.Error(), true)
		}
		if !opened.Mode().IsRegular() {
			return proto.TextResult("Cannot read memory file: memory note target must be a regular file", true)
		}
		if lstatInfo != nil && !os.SameFile(lstatInfo, opened) {
			return proto.TextResult("Cannot read memory file: memory note target changed during open", true)
		}
		data, err := io.ReadAll(io.LimitReader(f, MemoryToolMaxBytes+1))
		if err != nil {
			return proto.TextResult("Cannot read memory file: "+err.Error(), true)
		}
		if len(data) > MemoryToolMaxBytes {
			cut := MemoryToolMaxBytes
			for cut > 0 && !utf8.RuneStart(data[cut]) {
				cut--
			}
			return proto.TextResult(string(data[:cut])+"\n...(truncated)", false)
		}
		return proto.TextResult(string(data), false)
	}

	resolvedDir, target, _, err := ResolveMemoryTarget(dir, name, true)
	if err != nil {
		return proto.TextResult("Cannot write memory file: "+err.Error(), true)
	}

	tmp, err := os.CreateTemp(resolvedDir, ".mem-*.tmp")
	if err != nil {
		return proto.TextResult("Cannot stage memory file: "+err.Error(), true)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return proto.TextResult("Cannot set memory file permissions: "+err.Error(), true)
	}
	if _, err := tmp.WriteString(*content); err != nil {
		_ = tmp.Close()
		return proto.TextResult("Cannot write memory file: "+err.Error(), true)
	}
	if err := tmp.Close(); err != nil {
		return proto.TextResult("Cannot flush memory file: "+err.Error(), true)
	}
	if st, err := os.Lstat(target); err == nil && !st.Mode().IsRegular() {
		return proto.TextResult("Cannot write memory file: memory note target must be a regular file", true)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return proto.TextResult("Cannot commit memory file: "+err.Error(), true)
	}
	keep = true
	return proto.TextResult(fmt.Sprintf("Wrote %s (%d bytes).", name, len(*content)), false)
}

// ResolveMemoryTarget resolves the memory directory through any configured
// symlink and ensures the note file itself is a regular file (or absent when
// creating) inside it.
func ResolveMemoryTarget(dir, name string, create bool) (string, string, os.FileInfo, error) {
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", nil, err
		}
	} else if _, err := os.Lstat(dir); err != nil {
		return "", "", nil, err
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if !create && errors.Is(err, os.ErrNotExist) {
			return "", "", nil, errors.New("memory directory symlink target does not exist")
		}
		return "", "", nil, err
	}
	dinfo, err := os.Stat(resolvedDir)
	if err != nil {
		return "", "", nil, err
	}
	if !dinfo.IsDir() {
		return "", "", nil, errors.New("memory directory path is not a directory")
	}
	target := filepath.Join(resolvedDir, name)
	rel, err := filepath.Rel(resolvedDir, filepath.Clean(target))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || strings.ContainsRune(rel, filepath.Separator) {
		return "", "", nil, errors.New("invalid memory file path")
	}
	info, err := os.Lstat(target)
	if err == nil {
		if !info.Mode().IsRegular() {
			return "", "", nil, errors.New("memory note target must be a regular file")
		}
	} else if !create || !errors.Is(err, os.ErrNotExist) {
		return "", "", nil, err
	}
	return resolvedDir, target, info, nil
}
