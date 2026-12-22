// Memory selection reads only explicitly named assistant memory files for a guest context.
package localext

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// File is one selected Markdown memory file. Its fields stay private so the package owns the boundary.
type File struct {
	name    string
	content string
	info    os.FileInfo
}

// Name is the file's base name.
func (f File) Name() string { return f.name }

// Content is the file body.
func (f File) Content() string { return f.content }

// Info is the file information captured while listing; it may be nil when the filesystem omitted it.
func (f File) Info() os.FileInfo { return f.info }

// List reads exact filenames from dir. An empty names list preserves the owner's ordinary list behavior. MEMORY.md
// and any path-like name are rejected rather than filtered, so a bad guest selection fails closed.
func List(dir string, names []string) ([]File, error) {
	selected := map[string]bool{}
	for _, name := range names {
		if name == "MEMORY.md" || !memoryNameRe.MatchString(name) {
			return nil, errors.New("bad memory file name")
		}
		selected[name] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	files := []File{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") || len(selected) > 0 && !selected[entry.Name()] {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		info, _ := entry.Info()
		files = append(files, File{name: entry.Name(), content: string(b), info: info})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	return files, nil
}

// ListRecordFiles is the owner projection's read of one memory directory.
// It accepts old filenames and confines every read to a regular file in that
// directory. The legacy and guest list contracts stay unchanged.
func ListRecordFiles(dir string) ([]File, error) {
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return []File{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := []File{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		f, err := root.Open(entry.Name())
		if err != nil {
			continue
		}
		opened, statErr := f.Stat()
		if statErr != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, info) {
			f.Close()
			continue
		}
		content, readErr := io.ReadAll(f)
		f.Close()
		if readErr == nil {
			files = append(files, File{name: entry.Name(), content: string(content), info: opened})
		}
	}
	return files, nil
}
