package convworkapply

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// DedupBook remembers each machine's todo-linked child counts from its last complete fold. One-row subset refreshes
// have no child rows to inspect, so they reuse the counts for the rows they carry. Its zero value is ready.
type DedupBook struct {
	mu        sync.Mutex
	byMachine map[string]map[string]proto.SessionChildren
}

// DecorateWith collects the manager's todo facts, removes todo/child duplicates using the post-fold rows and the
// remembered complete-fold counts, and fills the session Work. The caller holds its todo lock while source runs.
func DecorateWith(book *DedupBook, machine string, sessions []proto.Session, full bool, source TodoSource) {
	facts := collect(source)
	origins := make(map[string]string, len(facts))
	for _, t := range facts {
		if t.origin != "" {
			origins[t.id] = t.origin
		}
	}
	dedup := fleetinventory.TodoLinkedChildren(sessions, origins)
	if book != nil {
		book.mu.Lock()
		if book.byMachine == nil {
			book.byMachine = map[string]map[string]proto.SessionChildren{}
		}
		if full {
			book.byMachine[machine] = dedup
		} else if saved := book.byMachine[machine]; saved != nil {
			for i := range sessions {
				if d, ok := saved[sessions[i].SessionID]; ok {
					dedup[sessions[i].SessionID] = d
				}
			}
		}
		book.mu.Unlock()
	}
	decorateFacts(sessions, time.Now(), facts, dedup)
}
