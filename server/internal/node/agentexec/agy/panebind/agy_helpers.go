package panebind

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// StandInTitle is the title the companion gives a conversation agy has not titled and that has no folder.
const StandInTitle = "Antigravity"

// MetadataRelPath is where agy's CLI keeps a summary of each of its conversations, under its data directory.
const MetadataRelPath = "cache/conversation_metadata.json"

// MetadataMaxBytes bounds the metadata file read for titles: a conversation's summary is under 2 KiB.
const MetadataMaxBytes = 16 << 20

// IsStandInTitle reports whether r's title is the companion's untitled stand-in (its folder name or standIn).
func IsStandInTitle(r proto.Session, standIn string) bool {
	return r.Title == standIn || r.Cwd != "" && r.Title == filepath.Base(r.Cwd)
}

// ResolvePaneTitle titles s for an agy pane using the precedence: non-stand-in companion title -> native metadata
// title -> transcript first prompt -> recorded start prompt when the current title is empty/agent/folder. Persona's
// sourced agent-start-*.sh shell title is always cleared first.
func ResolvePaneTitle(
	s *proto.Session,
	conversation, agent, standIn string,
	isStartScript func(string) bool,
	companionRow func(string) (proto.Session, bool),
	nativeTitle func() string,
	firstPromptTitle func() string,
	startTitle func() string,
) bool {
	if isStartScript != nil && isStartScript(s.Title) {
		s.Title = ""
	}
	if conversation != "" {
		if companionRow != nil {
			if r, ok := companionRow(agent + "-" + conversation); ok && r.Title != "" && (r.TitleManual || !IsStandInTitle(r, standIn)) {
				s.Title, s.TitleManual, s.TitleSource = r.Title, r.TitleManual, r.TitleSource
				return true
			}
		}
		if nativeTitle != nil {
			if title := nativeTitle(); title != "" {
				s.Title, s.TitleManual, s.TitleSource = title, false, proto.TitleSourceUnknown
				return true
			}
		}
		if firstPromptTitle != nil {
			if title := firstPromptTitle(); title != "" {
				s.Title, s.TitleManual, s.TitleSource = title, false, proto.TitleSourcePrompt
				return true
			}
		}
	}
	if startTitle != nil {
		if title := startTitle(); title != "" && (s.Title == "" || s.Title == agent || (s.Cwd != "" && s.Title == filepath.Base(s.Cwd))) {
			s.Title, s.TitleManual, s.TitleSource = title, false, proto.TitleSourcePrompt
			return true
		}
	}
	return false
}

// AgyTitleBook caches conversation titles parsed from agy's metadata file.
type AgyTitleBook struct {
	path   string
	file   os.FileInfo
	titles map[string]string
}

func (b *AgyTitleBook) title(id string) string {
	if b == nil {
		return ""
	}
	return b.titles[strings.ToLower(id)]
}

// readAgyTitles reads the titles in agy's metadata file at path, returning nil when it cannot be opened.
func readAgyTitles(path string, maxBytes int64) *AgyTitleBook {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	book := &AgyTitleBook{path: path, file: info}
	if info.Size() > maxBytes {
		return book
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil
	}
	var meta struct {
		Conversations map[string]struct {
			Summary *struct {
				Title string `json:"Title"`
			} `json:"summary"`
		} `json:"conversations"`
	}
	if int64(len(raw)) > maxBytes || json.Unmarshal(raw, &meta) != nil {
		return book
	}
	book.titles = make(map[string]string, len(meta.Conversations))
	for id, c := range meta.Conversations {
		if c.Summary == nil {
			continue
		}
		if title := strings.Join(strings.Fields(c.Summary.Title), " "); title != "" {
			book.titles[strings.ToLower(id)] = title
		}
	}
	return book
}

// AgyPlanArgvConflict reports whether argv carries permission flags incompatible with --mode plan.
func AgyPlanArgvConflict(argv []string) bool {
	for i := 0; i < len(argv); i++ {
		flag, val, hasVal := strings.Cut(argv[i], "=")
		switch flag {
		case "--dangerously-skip-permissions", "-dangerously-skip-permissions", "--yolo", "--":
			return true
		case "--mode", "-mode":
			if !hasVal && i+1 < len(argv) {
				i++
				val = argv[i]
			}
			if strings.TrimSpace(val) != proto.ModePlan {
				return true
			}
		}
	}
	return false
}

var agyScreenErrorIDRowRe = lazyre.New(`^Error ID: ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})-([0-9]+)$`)

// ParseAgyScreenErrorPlain finds agy's screen-only quota/API error block from plain text lines.
func ParseAgyScreenErrorPlain(plain, conversation string, inputSeq, maxGap, maxWrap int) (index int, message string, ok bool) {
	rows := strings.Split(strings.ReplaceAll(plain, "\r\n", "\n"), "\n")
	at, conv, idx := -1, "", 0
	for i := len(rows) - 1; i >= 0 && at < 0; i-- {
		if m := agyScreenErrorIDRowRe.FindStringSubmatch(strings.TrimSpace(rows[i])); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil {
				at, conv, idx = i, m[1], n
			}
		}
	}
	if at < 1 || conv != conversation || idx+1 <= inputSeq || idx+1-inputSeq > maxGap {
		return 0, "", false
	}
	var parts []string
	for i := at - 1; i >= 0 && i >= at-1-maxWrap; i-- {
		row := strings.TrimSpace(rows[i])
		if row == "" {
			return 0, "", false
		}
		if rest, warned := strings.CutPrefix(row, "⚠"); warned {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(rest, "️")))
			slices.Reverse(parts)
			if parts[0] == "" {
				return 0, "", false
			}
			return idx, strings.Join(parts, " "), true
		}
		parts = append(parts, row)
	}
	return 0, "", false
}

// AgyResolveNativeTitle loads or reuses a cached AgyTitleBook for path and returns conversation's title.
func AgyResolveNativeTitle(
	path, conversation string,
	maxBytes int64,
	passBooks *map[string]*AgyTitleBook,
	loadCached func(path string) *AgyTitleBook,
	storeCached func(path string, book *AgyTitleBook),
	sameFile func(a, b os.FileInfo) bool,
) string {
	if passBooks != nil {
		if book, ok := (*passBooks)[path]; ok {
			return book.title(conversation)
		}
	}
	remember := func(book *AgyTitleBook) {
		if passBooks == nil {
			return
		}
		if *passBooks == nil {
			*passBooks = map[string]*AgyTitleBook{}
		}
		(*passBooks)[path] = book
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		remember(nil)
		return ""
	}
	book := loadCached(path)
	if book == nil || book.path != path || !sameFile(info, book.file) || time.Since(info.ModTime()) <= time.Second {
		if book = readAgyTitles(path, maxBytes); book == nil {
			remember(nil)
			return ""
		}
		storeCached(path, book)
	}
	remember(book)
	return book.title(conversation)
}

// IsNativeExecutablePath reports whether path begins with a recognized native executable binary header
// (ELF, Mach-O 32/64/fat, or valid PE with DOS header + PE\x00\x00 signature), distinguishing real compiled
// binaries from shebang-free shell scripts (including text starting with "MZ").
func IsNativeExecutablePath(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	var head [64]byte
	n, err := f.Read(head[:])
	if err != nil || n < 4 {
		return false
	}
	if head[0] == 'M' && head[1] == 'Z' {
		if n < 64 {
			return false
		}
		peOff := int64(binary.LittleEndian.Uint32(head[60:64]))
		if peOff < 64 || peOff+4 > info.Size() {
			return false
		}
		var sig [4]byte
		if sn, rerr := f.ReadAt(sig[:], peOff); rerr != nil || sn < 4 {
			return false
		}
		return sig[0] == 'P' && sig[1] == 'E' && sig[2] == 0 && sig[3] == 0
	}
	if head[0] == 0x7f && head[1] == 'E' && head[2] == 'L' && head[3] == 'F' {
		return true
	}
	u := uint32(head[0])<<24 | uint32(head[1])<<16 | uint32(head[2])<<8 | uint32(head[3])
	switch u {
	case 0xfeedface, 0xcefaedfe, 0xfeedfacf, 0xcffaedfe, 0xcafebabe, 0xbebafeca, 0xcafebabf, 0xbfbafeca:
		return true
	}
	return false
}
