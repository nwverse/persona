package kb

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const projectLogArchiveDir = "logs"

// validProjectLogShardName reports whether name is a safe, plain Markdown archive shard filename
// directly under projects/<slug>/logs/.
func validProjectLogShardName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") || len(name) <= len(".md") {
		return false
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return false
	}
	return true
}

// isProjectLogShardRel reports whether a store-relative slash path names a project archive log shard
// at projects/<slug>/logs/<shard>.md.
func isProjectLogShardRel(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 4 || parts[0] != KindProject || parts[1] == "" || strings.HasPrefix(parts[1], ".") {
		return false
	}
	return parts[2] == projectLogArchiveDir && validProjectLogShardName(parts[3])
}

// isProjectLogShardPath reports whether a filesystem or store-relative path ends with logs/<shard>.md.
func isProjectLogShardPath(path string) bool {
	return filepath.Base(filepath.Dir(path)) == projectLogArchiveDir && validProjectLogShardName(filepath.Base(path))
}

// validProjectSlug reports whether slug is a single non-traversal project directory identifier.
func validProjectSlug(slug string) bool {
	if slug == "" || slug == "." || slug == ".." || strings.ContainsAny(slug, "/\\") || strings.Contains(slug, "..") {
		return false
	}
	return SafeID(slug) != ""
}

// openRegularFileStrict opens path only if path itself is a regular file (never a symlink) and
// the opened descriptor matches the Lstat inode.
func openRegularFileStrict(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, &fs.PathError{Op: "open", Path: path, Err: errors.New("not a regular file")}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fInfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fInfo.Mode().IsRegular() || !os.SameFile(info, fInfo) {
		_ = f.Close()
		return nil, nil, &fs.PathError{Op: "open", Path: path, Err: errors.New("file changed during open")}
	}
	return f, fInfo, nil
}

// projectLogShardsInDir returns the sorted, regular, non-empty Markdown archive shards directly
// under <projectDir>/logs/. Symlinked project or logs directories return an error; symlinked or
// non-regular entries inside logs/ and empty shards are skipped.
func projectLogShardsInDir(projectDir string) ([]string, error) {
	pInfo, err := os.Lstat(projectDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if pInfo.Mode()&os.ModeSymlink != 0 || !pInfo.IsDir() {
		return nil, &fs.PathError{Op: "stat", Path: projectDir, Err: errors.New("not a regular directory")}
	}
	logsDir := filepath.Join(projectDir, projectLogArchiveDir)
	lInfo, err := os.Lstat(logsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if lInfo.Mode()&os.ModeSymlink != 0 || !lInfo.IsDir() {
		return nil, &fs.PathError{Op: "stat", Path: logsDir, Err: errors.New("not a regular directory")}
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !validProjectLogShardName(name) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() {
			continue
		}
		full := filepath.Join(logsDir, name)
		if filepath.Dir(full) != logsDir {
			continue
		}
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(logsDir, name)
	}
	return paths, nil
}

func (s *Store) projectLogShardPaths(slug string) ([]string, error) {
	if !validProjectSlug(slug) {
		return nil, nil
	}
	return projectLogShardsInDir(s.path(KindProject, slug))
}

// readProjectLogLinesFromDir reads all lines in chronological order across a project directory's
// archive shards and active log.md without following symlinks or merging lines across shard boundaries.
func readProjectLogLinesFromDir(projectDir string) ([]string, bool) {
	shards, err := projectLogShardsInDir(projectDir)
	if err != nil {
		return nil, false
	}
	var lines []string
	foundAny := false
	appendLines := func(path string) {
		raw, ok, err := readRegularFileStrict(path)
		if err != nil || !ok || len(raw) == 0 {
			return
		}
		foundAny = true
		trimmed := strings.TrimRight(string(raw), "\n")
		if trimmed == "" {
			return
		}
		lines = append(lines, strings.Split(trimmed, "\n")...)
	}
	for _, shard := range shards {
		appendLines(shard)
	}
	appendLines(filepath.Join(projectDir, "log.md"))
	return lines, foundAny
}

type projectLogSegment struct {
	path   string
	info   os.FileInfo
	inline []byte
	start  int64
	size   int64
}

// projectLogStream exposes historical archive shards (projects/<slug>/logs/*.md) followed by the
// active tail (projects/<slug>/log.md) as a single continuous io.ReaderAt with at most one file
// descriptor open at a time.
type projectLogStream struct {
	segments []projectLogSegment
	total    int64
	openIdx  int
	openFile *os.File
}

func (s *Store) openProjectLogStream(slug string) (*projectLogStream, error) {
	stream := &projectLogStream{openIdx: -1}
	if !validProjectSlug(slug) {
		return stream, nil
	}
	shards, err := s.projectLogShardPaths(slug)
	if err != nil {
		return nil, err
	}
	var raw []projectLogSegment
	for _, shardPath := range shards {
		info, err := os.Lstat(shardPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		raw = append(raw, projectLogSegment{path: shardPath, info: info, size: info.Size()})
	}
	activePath := s.path(KindProject, slug, "log.md")
	activeInfo, err := os.Lstat(activePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	} else {
		if !activeInfo.Mode().IsRegular() {
			return nil, &fs.PathError{Op: "open", Path: activePath, Err: errors.New("not a regular file")}
		}
		if activeInfo.Size() > 0 {
			raw = append(raw, projectLogSegment{path: activePath, info: activeInfo, size: activeInfo.Size()})
		}
	}
	if len(raw) == 0 {
		return stream, nil
	}
	if len(raw) == 1 {
		raw[0].start = 0
		stream.segments = raw
		stream.total = raw[0].size
		return stream, nil
	}

	var offset int64
	segments := make([]projectLogSegment, 0, len(raw))
	for i, seg := range raw {
		seg.start = offset
		segments = append(segments, seg)
		offset += seg.size
		if i < len(raw)-1 {
			endsWithNL, err := regularFileEndsWithNewline(seg.path, seg.info, seg.size)
			if err != nil {
				return nil, err
			}
			if !endsWithNL {
				segments = append(segments, projectLogSegment{inline: []byte{'\n'}, start: offset, size: 1})
				offset++
			}
		}
	}
	stream.segments = segments
	stream.total = offset
	return stream, nil
}

func regularFileEndsWithNewline(path string, expected os.FileInfo, size int64) (bool, error) {
	f, fInfo, err := openRegularFileStrict(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if !os.SameFile(expected, fInfo) || fInfo.Size() < size {
		return false, &fs.PathError{Op: "read", Path: path, Err: errors.New("file changed during read")}
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], size-1); err != nil {
		return false, err
	}
	return b[0] == '\n', nil
}

func (st *projectLogStream) Size() int64 { return st.total }

func (st *projectLogStream) Close() error {
	if st == nil || st.openFile == nil {
		return nil
	}
	err := st.openFile.Close()
	st.openFile = nil
	st.openIdx = -1
	return err
}

func (st *projectLogStream) openSegment(idx int) (*os.File, error) {
	if st.openIdx == idx && st.openFile != nil {
		return st.openFile, nil
	}
	if st.openFile != nil {
		_ = st.openFile.Close()
		st.openFile = nil
		st.openIdx = -1
	}
	seg := &st.segments[idx]
	f, fInfo, err := openRegularFileStrict(seg.path)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(seg.info, fInfo) || fInfo.Size() < seg.size {
		_ = f.Close()
		return nil, &fs.PathError{Op: "read", Path: seg.path, Err: errors.New("file changed during read")}
	}
	st.openFile = f
	st.openIdx = idx
	return f, nil
}

func (st *projectLogStream) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= st.total {
		return 0, io.EOF
	}
	idx := sort.Search(len(st.segments), func(i int) bool {
		return st.segments[i].start+st.segments[i].size > off
	})
	totalRead := 0
	for len(p) > 0 && idx < len(st.segments) {
		seg := &st.segments[idx]
		relOff := off - seg.start
		want := int(min(int64(len(p)), seg.size-relOff))
		if seg.inline != nil {
			copy(p[:want], seg.inline[relOff:relOff+int64(want)])
		} else {
			f, err := st.openSegment(idx)
			if err != nil {
				return totalRead, err
			}
			n, err := f.ReadAt(p[:want], relOff)
			if err != nil && !errors.Is(err, io.EOF) {
				return totalRead + n, err
			}
			if n < want {
				return totalRead + n, io.ErrUnexpectedEOF
			}
		}
		totalRead += want
		off += int64(want)
		p = p[want:]
		idx++
	}
	if len(p) > 0 {
		return totalRead, io.EOF
	}
	return totalRead, nil
}
