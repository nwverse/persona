package entrysources

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// LedgerSessions identifies the source conversations that need a space and
// those whose entries still need category lookup.
func LedgerSessions(entries []proto.AssistantEntry) (sessions, untagged []string) {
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
	return sessions, untagged
}

// LedgerCategories reads the inherited categories once for the selection.
func LedgerCategories(ctx context.Context, store infotag.CategoryStore, untagged []string, tagging bool, waiting func(string) bool, logf func(string, ...any)) func(string) ([]string, bool) {
	var rows map[string][]db.InfoCategory
	readOK := true
	if store != nil && len(untagged) > 0 {
		rctx, cancel := context.WithTimeout(ctx, infotag.StoreTimeout)
		var err error
		rows, err = store.InfoCategories(rctx, db.InfoCategoryConversation, untagged)
		cancel()
		if err != nil {
			logf("memory: entry categories: %v", err)
			readOK = false
		}
	}
	return func(sid string) ([]string, bool) {
		var cats []string
		for _, r := range rows[sid] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if tagging {
			return cats, readOK && len(rows[sid]) > 0 && !waiting(sid)
		}
		return cats, sid == "" || readOK
	}
}

// LedgerUses classifies entries using the caller's snapshot of source spaces
// and categories. It caches each space's classification for this selection.
func LedgerUses(normalize func([]string) ([]string, bool), floorOf func(string) ([]string, bool), spaceOf func(string) (string, bool), inherited func(string) ([]string, bool)) func(proto.AssistantEntry) sceneuse.InfoUse {
	type floor struct {
		cats []string
		ok   bool
	}
	floors := map[string]floor{}
	return func(e proto.AssistantEntry) sceneuse.InfoUse {
		sid := e.Source.Session
		track, trackKnown := e.OriginSpace, true
		if sid != "" {
			told, known := spaceOf(sid)
			switch {
			case known && told != track:
				track, trackKnown = told, track == ""
			case !known && track == "":
				track, trackKnown = memoryapp.UnknownTrack, false
			}
		}
		cats, ok := normalize(e.Category)
		f, found := floors[track]
		if !found {
			f.cats, f.ok = floorOf(track)
			floors[track] = f
		}
		known := ok && f.ok && trackKnown
		if len(cats) == 0 {
			var inheritedKnown bool
			cats, inheritedKnown = inherited(sid)
			known = known && inheritedKnown
		}
		cats, _ = normalize(append(cats, f.cats...))
		return sceneuse.InfoUse{Categories: cats, Known: known, SourceTrack: track}
	}
}
