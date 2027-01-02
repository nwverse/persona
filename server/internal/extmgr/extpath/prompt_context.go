package extpath

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// ProjectContextMost is the most of one project's file that is used, per extension.
	ProjectContextMost = 1536
	// DirectionContextMost is the most of one direction's file that is used, per extension.
	DirectionContextMost = 1536
	// InboxContextMost is the most of the Inbox file that is used, per extension.
	InboxContextMost = 1 << 10
)

var (
	projectSlug        = lazyre.New(`^[\p{L}\p{N}][\p{L}\p{N}-]{0,79}$`)
	directionContextID = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

// ValidProjectSlug reports whether slug is a safe project_context file stem.
func ValidProjectSlug(slug string) bool { return projectSlug.MatchString(slug) }

// ValidDirectionContextID reports whether id is a safe direction_context file stem.
func ValidDirectionContextID(id string) bool { return directionContextID.MatchString(id) }

// ClipLines cuts s to at most most bytes at a line end (at a UTF-8 character boundary when its first line is longer),
// returning the clipped text and whether it was cut.
func ClipLines(s string, most int) (string, bool) {
	if len(s) <= most {
		return s, false
	}
	cut := s[:most]
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	} else {
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
	}
	return strings.TrimSpace(cut), true
}

// ScanDirContext scans rel within fsys for regular "<key>.md" files matching match, reading each with read.
func ScanDirContext(fsys fs.FS, rel string, limit int, match func(string) bool,
	read func(file string, limit int) (text string, truncated bool, size int, err error),
	digest func(string) string,
) (totalBytes int, files, digests, cut []string, err error) {
	entries, err := fs.ReadDir(fsys, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil, nil, nil, nil
	}
	if err != nil {
		return 0, nil, nil, nil, err
	}
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".md")
		if !ok || !e.Type().IsRegular() || !match(key) {
			continue
		}
		text, truncated, size, err := read(path.Join(rel, e.Name()), limit)
		totalBytes += size
		if err != nil {
			return totalBytes, files, digests, cut, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if text == "" {
			continue
		}
		files = append(files, key)
		digests = append(digests, key+" "+digest(text))
		if truncated {
			cut = append(cut, key)
		}
	}
	return totalBytes, files, digests, cut, nil
}
