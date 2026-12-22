package nodekit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// ExecuteMemoryFileOp executes memory_read or memory_write against dir with symlink/regular-file verification.
func ExecuteMemoryFileOp(dir, tool, readName, name string, content *string, maxBytes int, openFile func(*os.Root, string) (*os.File, error)) proto.ToolResult {
	if tool == readName {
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
		f, err := openFile(root, name)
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
		data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
		if err != nil {
			return proto.TextResult("Cannot read memory file: "+err.Error(), true)
		}
		if len(data) > maxBytes {
			cut := maxBytes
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

// ResolveMemoryTarget resolves the memory directory through any user-configured symlink and ensures
// the note file itself is a regular file (or absent when creating) inside it.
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
