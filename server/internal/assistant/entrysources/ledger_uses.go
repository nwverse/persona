package entrysources

import (
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// LedgerUses classifies a snapshot of ledger entries from their source spaces and categories.
func LedgerUses(entries []proto.AssistantEntry, tagging bool, readSpaces func([]string) func(string) (string, bool), readCategories func([]string) (map[string][]db.InfoCategory, bool), readFloor func(string) ([]string, bool), categories func([]string) ([]string, bool), tagWaiting func(string) bool) func(proto.AssistantEntry) sceneuse.InfoUse {
	type floor struct {
		cats []string
		ok   bool
	}
	floors := map[string]floor{}
	floorOf := func(space string) ([]string, bool) {
		if f, ok := floors[space]; ok {
			return f.cats, f.ok
		}
		cats, ok := readFloor(space)
		floors[space] = floor{cats, ok}
		return cats, ok
	}
	var sessions, untagged []string
	seen, seenUntagged := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		sid := e.Source.Session
		if sid == "" {
			continue
		}
		if !seen[sid] {
			seen[sid] = true
			sessions = append(sessions, sid)
		}
		if len(e.Category) == 0 && !seenUntagged[sid] {
			seenUntagged[sid] = true
			untagged = append(untagged, sid)
		}
	}
	var sourceSpace func(string) (string, bool)
	if len(sessions) > 0 {
		sourceSpace = readSpaces(sessions)
	}
	rows, readOK := readCategories(untagged)
	return func(e proto.AssistantEntry) sceneuse.InfoUse {
		sid := e.Source.Session
		var space string
		var known bool
		if sid != "" && sourceSpace != nil {
			space, known = sourceSpace(sid)
		}
		return memoryapp.ClassifyEntry(e, space, known, tagging, readOK, tagWaiting(sid), rows[sid], floorOf, categories)
	}
}
