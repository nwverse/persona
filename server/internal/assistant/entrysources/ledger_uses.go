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
		if sourceSpace != nil && sid != "" {
			space, known = sourceSpace(sid)
		}
		return memoryapp.ClassifyEntry(e, space, known, tagging, readOK, tagWaiting(sid), rows[sid], floorOf, categories)
	}
}

// ExtensionUses classifies extension entries using the declared source track and its category floor.
func ExtensionUses(tagged bool, readFloor func(string) ([]string, bool), categories func([]string) ([]string, bool)) func(proto.AssistantEntry) sceneuse.InfoUse {
	return func(e proto.AssistantEntry) sceneuse.InfoUse {
		cats, ok := categories(e.Category)
		if !tagged {
			return sceneuse.InfoUse{Categories: cats, SourceTrack: memoryapp.UnknownTrack}
		}
		floor, floorOK := readFloor(e.OriginSpace)
		cats, _ = categories(append(cats, floor...))
		return sceneuse.InfoUse{Categories: cats, Known: ok && floorOK, SourceTrack: e.OriginSpace}
	}
}
