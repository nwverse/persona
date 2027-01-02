package light

// Local is one node's private OMP stopped-session state beyond the bounded recent scan: the uncapped sessions.history
// catalog, the parsed transcript cache for old stopped sessions and the session files herdr's omp integration
// reported (placement commits). The bounded recent scan stays the zero-value DiskStore handle the node root keeps
// (disk.go); the root only consumes its Sessions results. Every cache and the reported-file map are private here and
// guarded by their own locks; the node passes value facts (home, live-pane snapshots) and receives values/results.

import (
	"path/filepath"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// Local owns the node's uncapped catalog, transcript cache and reported session-file map. A zero value is ready to
// use: the caches are made on first access.
type Local struct {
	mu          sync.Mutex
	full        *FullIndex
	transcripts *TranscriptCache
	files       map[string]string
}

// ready lazily makes the caches once. The pointers are immutable afterwards, so readers that arrive after ready()
// returns need not hold mu; the unlock in ready synchronizes them.
func (l *Local) ready() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.full == nil {
		l.full = NewFullIndex()
	}
	if l.transcripts == nil {
		l.transcripts = NewTranscriptCache()
	}
	if l.files == nil {
		l.files = map[string]string{}
	}
}

func sessionsDir(home string) string {
	return filepath.Join(AgentDir(home), "sessions")
}

// FullSessions returns every stopped session file under home's omp agent directory, newest first, whatever its age
// or count. It is the uncapped counterpart of the bounded DiskStore.Sessions scan.
func (l *Local) FullSessions(home string) []DiskSession {
	l.ready()
	return l.full.Sessions(sessionsDir(home))
}

// FullFind resolves id through the uncapped catalog.
func (l *Local) FullFind(home, id string) (DiskSession, bool) {
	if id == "" {
		return DiskSession{}, false
	}
	l.ready()
	return l.full.Find(sessionsDir(home), id)
}

// ReadTranscript returns the mapped items and the source line count of a stopped session file, cached by mtime/size.
func (l *Local) ReadTranscript(path string) ([]proto.Item, int, error) {
	l.ready()
	items, lines, _, err := l.transcripts.Read(path)
	return items, lines, err
}

// RecordFile remembers the session file herdr's omp integration reported for id when a scan commit records the
// placement. An empty id or path is ignored.
func (l *Local) RecordFile(id, path string) {
	if id == "" || path == "" {
		return
	}
	l.ready()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.files[id] = path
}

// File returns the session file herdr reported for id, empty when none was reported.
func (l *Local) File(id string) string {
	if id == "" {
		return ""
	}
	l.ready()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.files[id]
}
