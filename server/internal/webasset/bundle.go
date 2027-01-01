package webasset

import (
	"bytes"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
)

// BundleFiles serves a validated extension bundle. The caller freezes the map
// and its bytes before publishing it. Each open gets an independent seek cursor.
type BundleFiles map[string][]byte

func (files BundleFiles) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if data, ok := files[name]; ok {
		return &bundleFile{Reader: bytes.NewReader(data), name: path.Base(name)}, nil
	}
	// Look manifests enumerate assets with WalkDir. Directories are implicit,
	// including the root of an empty bundle.
	prefix := ""
	if name != "." {
		prefix = name + "/"
	}
	children := make(map[string]fs.DirEntry)
	for key, data := range files {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok || rest == "" {
			continue
		}
		child, _, dir := strings.Cut(rest, "/")
		if dir {
			if _, exists := files[prefix+child]; exists {
				continue
			}
			data = nil
		}
		children[child] = fs.FileInfoToDirEntry(&bundleFile{Reader: bytes.NewReader(data), name: child, dir: dir})
	}
	if name != "." && len(children) == 0 {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	d := &bundleDir{bundleFile: bundleFile{Reader: bytes.NewReader(nil), name: path.Base(name), dir: true}}
	for _, child := range slices.Sorted(maps.Keys(children)) {
		d.entries = append(d.entries, children[child])
	}
	return d, nil
}

type bundleFile struct {
	*bytes.Reader
	name string
	dir  bool
}

func (f *bundleFile) Close() error               { return nil }
func (f *bundleFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *bundleFile) Name() string               { return f.name }
func (f *bundleFile) Mode() fs.FileMode {
	if f.dir {
		return fs.ModeDir | 0555
	}
	return 0644
}
func (*bundleFile) ModTime() time.Time { return time.Time{} }
func (f *bundleFile) IsDir() bool      { return f.dir }
func (*bundleFile) Sys() any           { return nil }

type bundleDir struct {
	bundleFile
	entries []fs.DirEntry
}

func (d *bundleDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n > 0 && len(d.entries) == 0 {
		return nil, io.EOF
	}
	if n <= 0 || n > len(d.entries) {
		n = len(d.entries)
	}
	entries := d.entries[:n]
	d.entries = d.entries[n:]
	return entries, nil
}
