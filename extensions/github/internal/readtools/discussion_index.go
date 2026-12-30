package readtools

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type discussionIdentity struct {
	Viewer                    discussionViewer
	Repo, RepoID, PullID      string
	Head, Base, State, Author string
	Number, Count             int
}

type commentStamp struct {
	ID, Number, Actor string
	Created, Updated  time.Time
	Minimized         bool
}

type threadStamp struct {
	ID, Path, Subject, Side, StartSide   string
	Line, Start, Original, OriginalStart int
	Resolved, Outdated                   bool
	Count                                int
	Opening, Latest                      commentStamp
}

type discussionSnapshot struct {
	identity discussionIdentity
	threads  []threadStamp
}

func validDiscussionValue(value string) bool {
	return value != "" && len(value) <= 512 && utf8.ValidString(value) &&
		strings.IndexFunc(value, func(r rune) bool {
			return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError
		}) < 0
}

func actorLogin(author *discussionActor) (string, error) {
	if author == nil {
		return "", nil
	}
	if !validDiscussionValue(author.Login) {
		return "", errDiscussionData
	}
	return author.Login, nil
}

// GitHub's fullDatabaseId can exceed the exact JSON integer range of
// downstream clients. Keep the decimal representation intact throughout.
func commentNumber(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	text := string(raw)
	if strings.HasPrefix(text, "\"") {
		if json.Unmarshal(raw, &text) != nil {
			return "", errDiscussionData
		}
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != text {
		return "", errDiscussionData
	}
	return text, nil
}

func (c discussionComment) stamp() (commentStamp, error) {
	var none commentStamp
	if !validDiscussionValue(c.ID) || c.Created.IsZero() || c.Updated.Before(c.Created) || c.Minimized == nil {
		return none, errDiscussionData
	}
	login, err := actorLogin(c.Author)
	if err != nil {
		return none, err
	}
	number, err := commentNumber(c.DatabaseID)
	if err != nil {
		return none, err
	}
	return commentStamp{ID: c.ID, Number: number, Actor: login, Created: c.Created.UTC(), Updated: c.Updated.UTC(), Minimized: *c.Minimized}, nil
}

func (n discussionNode) stamp() (threadStamp, error) {
	var none threadStamp
	if !validDiscussionValue(n.ID) || !safeFileName(n.Path) || n.Resolved == nil || n.Outdated == nil ||
		n.Subject != "LINE" && n.Subject != "FILE" || n.Side != "LEFT" && n.Side != "RIGHT" ||
		n.StartSide != "" && n.StartSide != "LEFT" && n.StartSide != "RIGHT" ||
		n.Opening.Count == nil || n.Latest.Count == nil || *n.Opening.Count < 1 || *n.Opening.Count > 1000000 ||
		*n.Latest.Count != *n.Opening.Count || len(n.Opening.Nodes) != 1 || len(n.Latest.Nodes) != 1 {
		return none, errDiscussionData
	}
	first, err := n.Opening.Nodes[0].stamp()
	if err != nil {
		return none, err
	}
	last, err := n.Latest.Nodes[0].stamp()
	if err != nil {
		return none, err
	}
	count := *n.Opening.Count
	if count == 1 && first != last || count > 1 && first.ID == last.ID || last.Created.Before(first.Created) {
		return none, errDiscussionData
	}
	out := threadStamp{
		ID: n.ID, Path: n.Path, Subject: n.Subject, Side: n.Side, StartSide: n.StartSide,
		Resolved: *n.Resolved, Outdated: *n.Outdated, Count: count, Opening: first, Latest: last,
	}
	for _, field := range []struct {
		from *int
		to   *int
	}{
		{n.Line, &out.Line}, {n.Start, &out.Start}, {n.Original, &out.Original}, {n.OriginalStart, &out.OriginalStart},
	} {
		if field.from == nil {
			continue
		}
		if *field.from <= 0 || *field.from > 2147483647 {
			return none, errDiscussionData
		}
		*field.to = *field.from
	}
	return out, nil
}

func (d *discussionIndex) verify(q discussionArgs) (discussionIdentity, error) {
	repo, pr := d.Repository, d.Repository.Pull
	page := pr.Threads
	if !validDiscussionValue(d.Viewer.ID) || !validDiscussionValue(d.Viewer.Login) ||
		!validDiscussionValue(repo.ID) || !strings.EqualFold(repo.Name, q.repo) || !validDiscussionValue(pr.ID) ||
		pr.Number != q.number || !fullCommit(pr.Base) || !fullCommit(pr.Head) ||
		pr.State != "OPEN" && pr.State != "CLOSED" && pr.State != "MERGED" ||
		page.Count == nil || *page.Count < 0 || page.Page.More == nil || page.Nodes == nil || len(page.Nodes) > discussionPageSize {
		return discussionIdentity{}, errDiscussionData
	}
	if *page.Count > discussionPageSize*discussionPages {
		return discussionIdentity{}, errDiscussionLimit
	}
	author, err := actorLogin(pr.Author)
	if err != nil {
		return discussionIdentity{}, err
	}
	return discussionIdentity{
		Viewer: d.Viewer, Repo: repo.Name, RepoID: repo.ID, PullID: pr.ID, Head: pr.Head, Base: pr.Base,
		Author: author, State: pr.State, Number: pr.Number, Count: *page.Count,
	}, nil
}

func loadDiscussions(ctx context.Context, q discussionArgs, read ThreadQuery) (discussionSnapshot, error) {
	var none, out discussionSnapshot
	owner, name, _ := strings.Cut(q.repo, "/")
	var cursor any
	cursors := map[string]bool{}
	seen := map[string]bool{}
	comments := map[string]bool{}
	numbers := map[string]bool{}
	for page := 0; page < discussionPages; page++ {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		var d discussionIndex
		vars := map[string]any{"owner": owner, "name": name, "number": q.number, "after": cursor}
		if err := read(ctx, discussionMetadataQuery, vars, &d); err != nil {
			return none, err
		}
		identity, err := d.verify(q)
		if err != nil {
			return none, err
		}
		if page == 0 {
			out.identity = identity
		} else if identity != out.identity {
			return none, errDiscussionStale
		}
		batch := d.Repository.Pull.Threads
		for _, node := range batch.Nodes {
			thread, err := node.stamp()
			if err != nil {
				return none, err
			}
			if seen[thread.ID] {
				return none, errDiscussionStale
			}
			seen[thread.ID] = true
			for index, comment := range []commentStamp{thread.Opening, thread.Latest} {
				if index == 1 && thread.Count == 1 {
					continue
				}
				if comments[comment.ID] || comment.Number != "" && numbers[comment.Number] {
					return none, errDiscussionData
				}
				comments[comment.ID] = true
				numbers[comment.Number] = true
			}
			out.threads = append(out.threads, thread)
		}
		if !*batch.Page.More {
			if len(out.threads) != identity.Count {
				return none, errDiscussionStale
			}
			slices.SortFunc(out.threads, func(a, b threadStamp) int {
				return cmp.Or(b.Latest.Created.Compare(a.Latest.Created), cmp.Compare(a.ID, b.ID))
			})
			return out, nil
		}
		next := batch.Page.Cursor
		if len(batch.Nodes) == 0 || len(out.threads) >= identity.Count || !validDiscussionValue(next) || cursors[next] {
			return none, errDiscussionData
		}
		cursors[next] = true
		cursor = next
	}
	return none, errDiscussionLimit
}
