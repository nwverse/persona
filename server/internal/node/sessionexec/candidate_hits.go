//persona:layer application
package sessionexec

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// scopedPageItems is how many items one older page of a scoped search reads.
const scopedPageItems = 2000

// HitReader searches one candidate's files.
type HitReader struct {
	mayMatch func(ctx context.Context, path string) bool
	open     func(id, path string) (*transcript.File, []proto.Item, error)
	scoped   bool
}

// NewHitReader builds a reader from the node's raw prefilter and how it opens a transcript; scoped is a search of one
// session (SessionsSearchParams.SessionID).
func NewHitReader(mayMatch func(ctx context.Context, path string) bool, open func(id, path string) (*transcript.File, []proto.Item, error), scoped bool) HitReader {
	return HitReader{mayMatch: mayMatch, open: open, scoped: scoped}
}

// Search searches c's newest file, and (for a continued Codex thread) its older segments, for words; ok is false when
// it has no hit to show at all. hitBytes is the total snippet length added (the caller's own size cap), and partial is
// true when ctx ended before every older segment of a continued Codex thread was searched.
//
// Across sessions it reads what opening the file parses: the end of a large one. Scoped, its answer is about the whole
// session, so it pages back to the file's first line, goes on counting past the hit cap, and is partial when any of the
// session could not be read.
func (r HitReader) Search(ctx context.Context, c SearchCandidate, words []string, includeTools bool) (sess devicewire.SearchSession, hitBytes int, partial bool, ok bool) {
	maxHits := SearchMaxHitsPerSession
	if r.scoped {
		maxHits = searchMaxHitsScoped
	}
	sess = devicewire.SearchSession{SessionID: wireids.SessionID(c.ID), Harness: c.Harness, Cwd: c.Cwd, Title: c.Title, UpdatedAt: c.Mtime}
	add := func(f *transcript.File, items []proto.Item, older bool) {
		hits, more, n := SearchItemsForHits(f, items, words, includeTools, maxHits-len(sess.Hits))
		if older {
			for i := range hits {
				hits[i].ItemID, hits[i].Seq, hits[i].Segment = "", 0, "older"
			}
		}
		sess.Hits = append(sess.Hits, hits...)
		sess.MoreHits += more
		hitBytes += n
	}
	if c.Path != "" {
		if r.mayMatch(ctx, c.Path) {
			f, items, err := r.open(c.ID, c.Path)
			if err == nil {
				if r.scoped {
					items, partial = readToStart(ctx, f, items)
				}
				add(f, items, false)
			} else if r.scoped {
				partial = true
			}
		} else if ctx.Err() != nil {
			return devicewire.SearchSession{}, 0, true, false
		}
	}
	for _, old := range c.OlderCodexSegments {
		if err := ctx.Err(); err != nil {
			partial = true
			break
		}
		if !r.scoped && len(sess.Hits) >= maxHits {
			break
		}
		if !r.mayMatch(ctx, old) {
			if ctx.Err() != nil {
				partial = true
				break
			}
			continue
		}
		of := transcript.NewFile(old)
		items, err := of.Refresh() // a file of its own, read once: every line it has, or the end of a large one
		if err != nil {
			partial = partial || r.scoped
			continue
		}
		if r.scoped {
			var cut bool
			items, cut = readToStart(ctx, of, items)
			partial = partial || cut
		}
		add(of, items, true)
	}
	if len(sess.Hits) == 0 {
		return devicewire.SearchSession{}, 0, partial, false
	}
	return sess, hitBytes, partial, true
}

// readToStart pages f back to its first line and returns every item it then shows; partial when ctx ended or the file
// changed before that. It is matched only afterwards: an older page can hold the fork that abandons a branch already read,
// whose items the transcript then takes out. ctx is checked between pages, so one page may finish past the deadline.
func readToStart(ctx context.Context, f *transcript.File, items []proto.Item) (all []proto.Item, partial bool) {
	before := 0
	if len(items) > 0 {
		before = items[0].Seq
	}
	for {
		if ctx.Err() != nil {
			partial = true
			break
		}
		page, more, _ := f.Page(before, scopedPageItems)
		if len(page) > 0 {
			before = page[0].Seq
		}
		if !more {
			break
		}
		if len(page) == 0 {
			partial = true
			break
		}
	}
	all, _ = f.LoadedItems()
	return all, partial
}
