package readtools

import (
	"context"
	"encoding/json"
	"slices"
)

// ReviewDiscussions returns the same compact JSON for Assistant and
// catalog calls. Fetch only the visible endpoints' text and verify the
// complete metadata on both sides of that selection, including pages
// beyond the requested one.
func ReviewDiscussions(ctx context.Context, raw json.RawMessage, validRepo func(string) bool, read ThreadQuery, scrub func(string) string) (string, error) {
	q, err := parseDiscussionArgs(raw, validRepo)
	if err != nil {
		return "", err
	}
	snapshot, err := loadDiscussions(ctx, q, read)
	if err != nil {
		return "", err
	}
	out, err := snapshot.project(ctx, q, read, scrub)
	if err != nil {
		return "", err
	}
	again, err := loadDiscussions(ctx, q, read)
	if err != nil {
		return "", err
	}
	if snapshot.identity != again.identity || !slices.Equal(snapshot.threads, again.threads) {
		return "", errDiscussionStale
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return out.encode()
}

func (s discussionSnapshot) project(ctx context.Context, q discussionArgs, read ThreadQuery, scrub func(string) string) (discussionReport, error) {
	var none discussionReport
	id := s.identity
	out := discussionReport{
		ID: ThreadID(id.Repo, id.Number), Number: id.Number, State: id.State, Head: id.Head, Base: id.Base,
		Offset: q.offset, Section: q.section, Revision: s.revision(q), Filtered: q.path != "",
	}
	if out.Revision == "" || q.revision != "" && q.revision != out.Revision {
		return none, errDiscussionStale
	}
	var selected []threadStamp
	byFile := map[string]discussionTotals{}
	for _, t := range s.threads {
		if q.path != "" && t.Path != q.path {
			continue
		}
		out.Totals.count(t, id)
		if q.section == "files" {
			counts := byFile[t.Path]
			counts.count(t, id)
			byFile[t.Path] = counts
		} else if q.includes(t, id) {
			selected = append(selected, t)
		}
	}
	if q.section == "summary" {
		out.Matches = out.Totals.Threads
		return out, nil
	}
	out.Matches = len(selected) + len(byFile)
	if q.offset != 0 && q.offset >= out.Matches {
		return none, errDiscussionInput
	}
	end := min(q.offset+discussionDetailSize, out.Matches)
	if q.section == "files" {
		out.Files = orderedDiscussionFiles(byFile)[q.offset:end]
		for i := range out.Files {
			out.Files[i].Path = scrub(out.Files[i].Path)
		}
		return out, nil
	}
	page := selected[q.offset:end]
	var excerpts map[string]string
	if q.excerpts {
		bodies, err := selectedExcerpts(ctx, page, id.Viewer, read, scrub)
		if err != nil {
			return none, err
		}
		excerpts = bodies
	}
	for _, t := range page {
		out.Rows = append(out.Rows, t.row(id, excerpts, scrub))
	}
	return out, nil
}

// Cap the serialized result, not just the source strings. Escaped
// punctuation can be much longer than the visible comment. Return fewer
// whole rows when necessary, retaining a continuation for the next one.
func (r discussionReport) encode() (string, error) {
	for {
		n := len(r.Rows) + len(r.Files)
		if n > 0 && r.Offset+n < r.Matches {
			r.Next = r.Offset + n
		}
		encoded, err := json.Marshal(r)
		if err != nil {
			return "", errDiscussionData
		}
		if len(encoded) <= maxReviewAnswerBytes {
			return string(encoded), nil
		}
		if n <= 1 {
			return "", errDiscussionLimit
		}
		if len(r.Rows) > 0 {
			r.Rows = r.Rows[:n-1]
		} else {
			r.Files = r.Files[:n-1]
		}
	}
}
