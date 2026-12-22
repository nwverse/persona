// Memory selection reads only explicitly named assistant memory files for a guest context.
package localext

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/node/workspace"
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

// ListMemory builds the node memory RPC response for an already-resolved directory.
func ListMemory(dir string, a MemoryOp, managed bool) (map[string]any, error) {
	var selected []File
	var err error
	if a.RecordProjection && len(a.Names) == 0 {
		selected, err = ListRecordFiles(dir)
	} else {
		selected, err = List(dir, a.Names)
	}
	if err != nil {
		return nil, err
	}
	files := []MemoryFile{}
	for _, selectedFile := range selected {
		f := MemoryFile{Name: selectedFile.Name(), Content: selectedFile.Content()}
		if info := selectedFile.Info(); info != nil {
			f.regular = info.Mode().IsRegular()
			f.UpdatedAt = info.ModTime().UTC()
			if born, ok := workspace.FileBirth(filepath.Join(dir, f.Name), info); ok {
				f.CreatedAt = &born
			}
		}
		files = append(files, f)
	}
	if a.Cards {
		files = MemoryCards(files)
		if managed {
			for _, file := range files {
				file.Card.Revision, file.Card.EditMetadata = "", false
			}
		}
	}
	result := map[string]any{"files": files, "dir": dir}
	if a.RecordProjection {
		result["supports_revision_delete"] = !managed
	}
	return result, nil
}
