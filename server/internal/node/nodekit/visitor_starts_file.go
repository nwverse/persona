package nodekit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// VisitorStartsFile is the state-directory file of the visitors' starts under way on runtimes: those run on when the node's
// process does not.
const VisitorStartsFile = "visitor-starts.json"

// visitorBooks are this process's books by folder: a node made for the next hub connection goes on with the starts of the
// one before it.
var visitorBooks struct {
	sync.Mutex
	in map[string]*VisitorStarts
}

// Share makes v the book this process has for state directory dir. A new one begins with the visitors' starts the process
// before it left under way there: their answers are lost, and their sessions may have been made.
func (v *VisitorStarts) Share(dir string) {
	if dir == "" {
		return
	}
	visitorBooks.Lock()
	defer visitorBooks.Unlock()
	b := visitorBooks.in[dir]
	if b == nil {
		b = &VisitorStarts{path: filepath.Join(dir, VisitorStartsFile), under: map[*VisitorStart]struct{}{}}
		b.load()
		if visitorBooks.in == nil {
			visitorBooks.in = map[string]*VisitorStarts{}
		}
		visitorBooks.in[dir] = b
	}
	v.one = b
}

func (v *VisitorStarts) book() *VisitorStarts {
	if v.one != nil {
		return v.one
	}
	return v
}

// kept says whether s is in the file: a visitor's on a runtime. Any other's session is recorded before it runs.
func (s *VisitorStart) kept() bool { return s.scope != "" && s.before != nil }

// save writes the file: of each start its runtime, given id, folder, whether open, when it began or its answer was lost, and
// the sessions known before it. v.mu is held.
func (v *VisitorStarts) save() {
	if v.path == "" {
		return
	}
	starts := [][]string{}
	for s := range v.under {
		if !s.kept() {
			continue
		}
		at := s.began
		if !s.lost.IsZero() {
			at = s.lost
		}
		row := []string{s.scope, s.given, s.cwd, strconv.FormatBool(s.open), at.UTC().Format(time.RFC3339)}
		for id := range s.before {
			row = append(row, id)
		}
		starts = append(starts, row)
	}
	b, err := json.Marshal(starts)
	if tmp := v.path + ".tmp"; err == nil && os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, v.path)
	}
}

func (v *VisitorStarts) load() {
	var starts [][]string
	b, err := os.ReadFile(v.path)
	if err != nil || json.Unmarshal(b, &starts) != nil {
		return
	}
	for _, row := range starts {
		if len(row) < 5 {
			continue
		}
		at, err := time.Parse(time.RFC3339, row[4])
		if err != nil || time.Since(at) > lostStartFor {
			continue
		}
		s := &VisitorStart{all: v, scope: row[0], given: row[1], cwd: row[2], open: row[3] == "true", began: at, lost: at, before: map[string]bool{}}
		for _, id := range row[5:] {
			s.before[id] = true
		}
		v.under[s] = struct{}{}
	}
}
