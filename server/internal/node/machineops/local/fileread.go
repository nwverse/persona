package local

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/filemime"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
)

// MaxFileBytes caps what a client can pull in one file.read request: a bigger text file comes in pages.
const MaxFileBytes = 2 << 20

// FileReadHandle is the open-file interface used by ReadFile so tests can intercept reads.
type FileReadHandle interface {
	io.Reader
	io.ReaderAt
	io.Closer
	Stat() (os.FileInfo, error)
	Fd() uintptr
}

// FileReadDeps overrides file.read filesystem hooks in white-box tests. The concrete struct is
// unexported and exposed via alias so the application package adds no exported-field record.
type fileReadDeps struct {
	Size    func(os.FileInfo) int64
	Open    func(string) (FileReadHandle, error)
	IsSysfs func(FileReadHandle) (bool, error)
}

// FileReadDeps is the construction alias for fileReadDeps.
type FileReadDeps = fileReadDeps

// FileReadHost ports the node path resolution, guard and error hooks ReadFile needs.
type FileReadHost interface {
	ResolvePath(path, cwd string) string
	StatSafe(path string) (string, os.FileInfo, error)
	ExplainDenied(path string, err error) error
	FileChangedError() error
}

// fileContent is a file read for the file viewer (paths mentioned in a conversation).
type fileContent struct {
	Path      string   `json:"path"`
	Name      string   `json:"name"`
	Size      int64    `json:"size"`
	Mime      string   `json:"mime"`
	Text      string   `json:"text,omitempty"` // UTF-8 text files
	Data      string   `json:"data,omitempty"` // base64 for binary files (images, PDFs), unless asked with stream
	Truncated bool     `json:"truncated"`      // there is more after this page
	Offset    int64    `json:"offset"`         // where this page starts (bytes)
	Next      int64    `json:"next,omitempty"` // where the next page starts; 0 at the end
	IsDir     bool     `json:"is_dir"`
	Entries   []string `json:"entries,omitempty"` // directory listing (names, dirs end with /)
	// Stream: a binary file asked for with stream; its bytes come from file/download (Range), Revision pins them.
	Stream   bool   `json:"stream,omitempty"`
	Revision string `json:"revision,omitempty"`
}

// FileContent is the construction alias for fileContent.
type FileContent = fileContent

// ReadFile reads a file for the file viewer, a text file MaxFileBytes at a time from offset: a
// page that stops short of the end stops after a line's end. Directories are listed, binary files
// sent whole up to the cap (they are not paged), or with stream only described.
func ReadFile(host FileReadHost, deps *FileReadDeps, path, cwd string, offset int64, stream bool) (*FileContent, error) {
	open := func(p string) (FileReadHandle, error) { return os.Open(p) }
	isSysfs := fileReadIsSysfs
	if deps != nil && deps.Open != nil {
		open = deps.Open
	}
	if deps != nil && deps.IsSysfs != nil {
		isSysfs = deps.IsSysfs
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("empty path")
	}
	asked := path
	path = host.ResolvePath(asked, cwd)
	if path == "" {
		path = filepath.Clean(asked) // relative with no cwd: as the node's own working directory sees it
	}
	real, st, err := host.StatSafe(path)
	if err != nil {
		return nil, host.ExplainDenied(path, err)
	}
	size := st.Size()
	if deps != nil && deps.Size != nil {
		size = deps.Size(st)
	}
	fileChanged := func() error {
		if err := host.FileChangedError(); err != nil {
			return err
		}
		return errFileChangedLeaf
	}
	fc := &FileContent{Path: path, Name: filepath.Base(path), Size: size}
	if st.IsDir() {
		fc.IsDir = true
		ents, err := os.ReadDir(real)
		if err != nil {
			return nil, host.ExplainDenied(path, err)
		}
		for i, e := range ents {
			if i >= 500 {
				fc.Truncated = true
				break
			}
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			fc.Entries = append(fc.Entries, name)
		}
		return fc, nil
	}
	// A regular file whose size is 0 can still have content: Linux's /proc and /sys make theirs up as they are read
	// (#4172). Such a file is read to its end, a page at a time like any other; its size says nothing about the offset.
	madeUp := size == 0 && st.Mode().IsRegular()
	if offset < 0 || (!madeUp && offset > size) {
		return nil, fmt.Errorf("offset %d is outside the file (%d bytes)", offset, size)
	}
	f, err := open(real)
	if err != nil {
		return nil, host.ExplainDenied(path, err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !sameFileRead(st, opened) {
		return nil, fileChanged()
	}
	// Validate both the opened object and the checked path. A rename, symlink replacement or truncation between
	// the path check and the read must not make this page (or its stream revision) describe a different file.
	validate := func() error {
		after, err := f.Stat()
		if err != nil {
			return err
		}
		if !sameFileRead(st, after) {
			return fileChanged()
		}
		_, current, err := host.StatSafe(path)
		if err != nil {
			return host.ExplainDenied(path, err)
		}
		if !sameFileRead(st, current) {
			return fileChanged()
		}
		return nil
	}
	fc.Offset = offset
	if stream {
		fc.Revision = fileRevision(st)
		if offset == 0 && st.Mode().IsRegular() {
			head := make([]byte, filemime.SniffBytes)
			nr, err := f.ReadAt(head, 0)
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			if m := filemime.Mime(path, head[:nr]); machinefile.StreamedMIME(m) {
				if err := validate(); err != nil {
					return nil, err
				}
				fc.Mime, fc.Stream = m, true
				return fc, nil
			}
		}
	}
	var buf []byte
	var more bool
	var shortSysfs bool
	if madeUp {
		// One byte past the page says whether there is more; a device (size 0, not regular) is never read: /dev/zero
		// does not end.
		var r io.Reader = io.NewSectionReader(f, offset, MaxFileBytes+1)
		if offset == 0 {
			r = io.LimitReader(f, MaxFileBytes+1) // a plain read from the start, which every such file allows
		}
		buf, err = io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		if more = len(buf) > MaxFileBytes; more {
			buf = buf[:MaxFileBytes]
		} else {
			fc.Size = offset + int64(len(buf)) // as far as it goes: what the viewer shows as its size
		}
	} else {
		buf = make([]byte, min(size-offset, MaxFileBytes))
		want := len(buf)
		nr, readErr := f.ReadAt(buf, offset)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		buf = buf[:nr]
		if nr < want {
			if !errors.Is(readErr, io.EOF) {
				return nil, io.ErrUnexpectedEOF
			}
			if !st.Mode().IsRegular() {
				return nil, io.ErrUnexpectedEOF
			}
			virtual, err := isSysfs(f)
			if err != nil {
				return nil, err
			}
			if !virtual {
				if err := validate(); err != nil {
					return nil, err
				}
				return nil, io.ErrUnexpectedEOF
			}
			if nr == 0 && offset > 0 {
				if err := checkFileEnd(f, offset); err != nil {
					return nil, err
				}
			}
			fc.Size = offset + int64(nr)
			shortSysfs = true
		} else {
			more = size > offset+int64(nr)
			// A sysfs offset at the reported size may already be beyond the actual end.
			if len(buf) == 0 && offset > 0 && st.Mode().IsRegular() {
				virtual, err := isSysfs(f)
				if err != nil {
					return nil, err
				}
				if virtual {
					if err := checkFileEnd(f, offset); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	if err := validate(); err != nil {
		return nil, err
	}
	fc.Mime = filemime.Mime(path, buf[:min(len(buf), filemime.SniffBytes)])
	// Text is valid UTF-8 (a page may cut the last character) with no NUL bytes.
	if bytes.IndexByte(buf, 0) < 0 && (utf8.Valid(buf) || (more && utf8.Valid(machinefile.TrimTrailingPartialRune(buf)))) {
		text := machinefile.TrimTrailingPartialRune(buf)
		if more {
			// Stop after the last whole line, so the next page starts at a line (one longer than a page is cut).
			if i := bytes.LastIndexByte(text, '\n'); i >= 0 {
				text = text[:i+1]
			}
			fc.Next = offset + int64(len(text))
			fc.Truncated = true
		}
		fc.Text = string(text)
		if !strings.HasPrefix(fc.Mime, "text/") && !strings.Contains(fc.Mime, "json") && fc.Mime != "image/svg+xml" {
			fc.Mime = "text/plain; charset=utf-8"
		}
		return fc, nil
	}
	if offset > 0 {
		return nil, fmt.Errorf("binary files are read whole, not from an offset")
	}
	if stream {
		if shortSysfs {
			// The download endpoint still uses the stat size and revision in its stream descriptor.
			fc.Size = size
		}
		fc.Stream = true
		return fc, nil
	}
	fc.Truncated = more
	fc.Data = base64.StdEncoding.EncodeToString(buf)
	return fc, nil
}

// checkFileEnd distinguishes EOF from an offset past EOF without reading the whole file or trusting
// the reported stat size.
func checkFileEnd(f FileReadHandle, offset int64) error {
	var last [1]byte
	n, err := f.ReadAt(last[:], offset-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n == 0 {
		return fmt.Errorf("offset %d is outside the file", offset)
	}
	return nil
}

// PastRevision moves a new version's mtime past the old one's when the two would share a revision.
// A coarse clock can give a save of the same size the mtime the opened version had, and an editor
// still on that version would then overwrite it unasked.
func PastRevision(real string, old os.FileInfo) {
	for _, d := range []time.Duration{time.Microsecond, time.Second} {
		now, err := os.Stat(real)
		if err != nil || fileRevision(now) != fileRevision(old) {
			return
		}
		_ = os.Chtimes(real, time.Time{}, old.ModTime().Add(d)) // zero atime: left as it is
	}
}
