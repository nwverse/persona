package sessionlist

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionsearch"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sessionsSearch answers sessions.search: a bounded local scan of this node's own Agent sessions
// (sessions_search_scan.go), never a transcript, a path or the query itself in anything it logs. Only one scan
// runs per node at a time; a new call supersedes whatever sessions.search call is still running.
func (n Search) Run(ctx context.Context, p devicewire.SessionsSearchParams) (devicewire.SessionsSearchReply, error) {
	var none devicewire.SessionsSearchReply
	prep, err := sessionexec.PrepareSearch(p.Query, p.Harness, p.Limit, p.BudgetMS)
	if err == nil {
		err = n.publisher.AwaitConfig(ctx)
	}
	if err != nil {
		return none, err
	}

	parent := ctx // distinct from the budget's own deadline below: parent.Err() is the caller's own cancellation/deadline, never ours
	ctx, cancel := context.WithTimeout(ctx, prep.Budget)
	defer cancel()

	slot := sessionexec.NewSearchSlot(cancel)
	prev := n.searchBook.Begin(slot)
	if prev != nil {
		prev.Supersede()
	}
	defer n.searchBook.End(slot)

	reply := n.Scan(ctx, prep.Words, p, prep.Limit)
	if slot.Superseded() {
		return none, sessionexec.SupersededError()
	}
	if err := parent.Err(); err != nil {
		// The caller's own context ended — cancelled (rpc.cancel) or its own deadline, shorter than our budget —
		// never our own budget timeout (ctx's, derived from parent): that one still answers a normal partial reply.
		return none, err
	}
	return reply, nil
}

type SearchSource interface {
	SearchCandidates(context.Context) []sessionexec.SearchCandidate
	CodexAppSearchFile(context.Context, string) (string, bool, bool)
}
type Search struct {
	publisher  Publisher
	searchBook *transcriptindex.SearchBook[*sessionexec.SearchSlot]
	source     SearchSource
	pf         *sessionsearch.Prefilter
}

func (p Publisher) Search(book *transcriptindex.SearchBook[*sessionexec.SearchSlot], source SearchSource) Search {
	return Search{publisher: p, searchBook: book, source: source}
}
func (s Search) Candidates(ctx context.Context) []sessionexec.SearchCandidate {
	return s.source.SearchCandidates(ctx)
}
func (s Search) CodexAppFile(ctx context.Context, id string) (string, bool, bool) {
	return s.source.CodexAppSearchFile(ctx, id)
}
func (s Search) Scan(ctx context.Context, words []string, p devicewire.SessionsSearchParams, limit int) devicewire.SessionsSearchReply {
	s.pf = sessionsearch.NewPrefilter(words)
	return sessionexec.Scan(ctx, s, words, p, limit)
}

// Hits searches one candidate's newest file, and (for a continued Codex thread) its older
// segments, for words; ok is false when it has no hit to show at all. hitBytes is the total snippet length added
// (the caller's own size cap, sessions_search.go), and partial is true when ctx ended before every older segment
// of a continued Codex thread was searched.
func (n Search) Hits(ctx context.Context, c sessionexec.SearchCandidate, words []string, includeTools bool) (sess devicewire.SearchSession, hitBytes int, partial bool, ok bool) {
	sess = devicewire.SearchSession{SessionID: wireids.SessionID(c.ID), Harness: c.Harness, Cwd: c.Cwd, Title: c.Title, UpdatedAt: c.Mtime}
	moreHits := 0
	if c.Path != "" {
		if sessionsearch.FileMayMatch(ctx, c.Path, n.pf) {
			f, items, err := n.Transcript(c.ID, c.Path)
			if err == nil {
				hits, more, n := sessionexec.SearchItemsForHits(f, items, words, includeTools, sessionexec.SearchMaxHitsPerSession-len(sess.Hits))
				sess.Hits = append(sess.Hits, hits...)
				moreHits += more
				hitBytes += n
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
		if len(sess.Hits) >= sessionexec.SearchMaxHitsPerSession {
			break
		}
		if !sessionsearch.FileMayMatch(ctx, old, n.pf) {
			if ctx.Err() != nil {
				partial = true
				break
			}
			continue
		}
		of := transcript.NewFile(old)
		items, err := of.Refresh() // a file of its own, read once: every line it has
		if err != nil {
			continue
		}
		hits, more, n := sessionexec.SearchItemsForHits(of, items, words, includeTools, sessionexec.SearchMaxHitsPerSession-len(sess.Hits))
		for i := range hits {
			hits[i].ItemID, hits[i].Seq, hits[i].Segment = "", 0, "older"
		}
		sess.Hits = append(sess.Hits, hits...)
		moreHits += more
		hitBytes += n
	}
	sess.MoreHits = moreHits
	if len(sess.Hits) == 0 {
		return devicewire.SearchSession{}, 0, partial, false
	}
	return sess, hitBytes, partial, true
}

// Transcript opens path afresh for one search, never through the node's shared transcript.File
// (n.transcriptFile): that file's Refresh hands out only the lines appended since its last read, so a second search,
// or a search of a session someone has open, saw almost nothing; and its new lines are the live watch's to push
// (session_watch.go), which a search reading them first would have kept from the people watching. A rewind the node
// keeps for the session (applyPersistedRewind) is applied to this copy alone, so what is searched is what
// session.items shows. items are the visible items read.
func (n Search) Transcript(id, path string) (*transcript.File, []proto.Item, error) {
	f := transcript.NewFile(path)
	if _, _, err := f.RefreshSpan(); err != nil {
		return nil, nil, err
	}
	if n.publisher.state != nil {
		if st, ok := n.publisher.state.Get(id); ok && st.HasRewound() {
			st.RestoreRewound(f)
		}
	}
	items, _ := f.LoadedItems()
	return f, items, nil
}
