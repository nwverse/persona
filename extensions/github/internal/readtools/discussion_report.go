package readtools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type discussionTotals struct {
	Threads      int `json:"threads"`
	Comments     int `json:"comments"`
	Resolved     int `json:"resolved"`
	Unresolved   int `json:"unresolved"`
	CurrentOpen  int `json:"current_unresolved"`
	OutdatedOpen int `json:"outdated_unresolved"`
	FileLevel    int `json:"file_level"`
	NoReplies    int `json:"no_replies"`
	AuthorLast   int `json:"author_replied_last"`
	OtherLast    int `json:"other_replied_last"`
	UnknownLast  int `json:"unknown_last_reply"`
	ViewerLast   int `json:"viewer_replied_last"`
}

type discussionFile struct {
	Path   string           `json:"path"`
	Counts discussionTotals `json:"counts"`
}

type replyDetails struct {
	Number    string    `json:"comment_id,omitempty"`
	Role      string    `json:"role"`
	Viewer    bool      `json:"by_viewer"`
	At        time.Time `json:"created_at"`
	Edited    bool      `json:"updated_since_creation"`
	Minimized bool      `json:"minimized"`
	Excerpt   string    `json:"excerpt,omitempty"`
	Clipped   bool      `json:"clipped,omitempty"`
}

type discussionRow struct {
	Path          string        `json:"path"`
	Subject       string        `json:"subject"`
	Side          string        `json:"side"`
	StartSide     string        `json:"start_side,omitempty"`
	Line          int           `json:"line,omitempty"`
	Start         int           `json:"start_line,omitempty"`
	Original      int           `json:"original_line,omitempty"`
	OriginalStart int           `json:"original_start_line,omitempty"`
	Resolved      bool          `json:"resolved"`
	Outdated      bool          `json:"outdated"`
	Replies       int           `json:"replies"`
	Opening       replyDetails  `json:"opening"`
	Last          *replyDetails `json:"latest_reply,omitempty"`
	Link          string        `json:"link,omitempty"`
}

type discussionReport struct {
	ID       string           `json:"id"`
	Number   int              `json:"number"`
	State    string           `json:"state"`
	Head     string           `json:"head"`
	Base     string           `json:"base"`
	Totals   discussionTotals `json:"totals"`
	Section  string           `json:"section"`
	Filtered bool             `json:"path_filter_applied"`
	Matches  int              `json:"matches"`
	Revision string           `json:"revision"`
	Offset   int              `json:"offset"`
	Next     int              `json:"next_offset,omitempty"`
	Rows     []discussionRow  `json:"rows,omitempty"`
	Files    []discussionFile `json:"files,omitempty"`
}

func (t discussionIdentity) role(who string) string {
	if who == "" || t.Author == "" {
		return "unknown"
	}
	if strings.EqualFold(who, t.Author) {
		return "pull_author"
	}
	return "other"
}

func (c *discussionTotals) count(row threadStamp, id discussionIdentity) {
	c.Threads++
	c.Comments += row.Count
	if row.Subject == "FILE" {
		c.FileLevel++
	}
	if row.Resolved {
		c.Resolved++
	} else {
		c.Unresolved++
		if row.Outdated {
			c.OutdatedOpen++
		} else {
			c.CurrentOpen++
		}
	}
	if row.Count == 1 {
		c.NoReplies++
		return
	}
	switch id.role(row.Latest.Actor) {
	case "pull_author":
		c.AuthorLast++
	case "other":
		c.OtherLast++
	default:
		c.UnknownLast++
	}
	if strings.EqualFold(row.Latest.Actor, id.Viewer.Login) {
		c.ViewerLast++
	}
}

func (q discussionArgs) includes(row threadStamp, id discussionIdentity) bool {
	switch q.section {
	case "all":
		return true
	case "unresolved":
		return !row.Resolved
	case "resolved":
		return row.Resolved
	case "current":
		return !row.Resolved && !row.Outdated
	case "outdated":
		return !row.Resolved && row.Outdated
	case "unanswered":
		return row.Count == 1
	case "author_last":
		return row.Count > 1 && id.role(row.Latest.Actor) == "pull_author"
	case "other_last":
		return row.Count > 1 && id.role(row.Latest.Actor) == "other"
	case "my_last":
		return row.Count > 1 && strings.EqualFold(row.Latest.Actor, id.Viewer.Login)
	default:
		return false
	}
}

func (s discussionSnapshot) revision(q discussionArgs) string {
	mac := sha256.New()
	enc := json.NewEncoder(mac)
	for _, part := range []any{"github-review-threads-v1", s.identity, s.threads, q.section, q.path, q.excerpts} {
		if enc.Encode(part) != nil {
			return ""
		}
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func replySummary(meta commentStamp, id discussionIdentity, excerpts map[string]string) replyDetails {
	out := replyDetails{
		Number: meta.Number, Role: id.role(meta.Actor), Viewer: strings.EqualFold(meta.Actor, id.Viewer.Login),
		At: meta.Created, Edited: meta.Updated.After(meta.Created), Minimized: meta.Minimized,
	}
	if text, ok := excerpts[meta.ID]; ok && !meta.Minimized {
		out.Excerpt = text
		if utf8.RuneCountInString(text) > 240 {
			out.Clipped = true
			out.Excerpt = string([]rune(text)[:240])
		}
	}
	return out
}

func (t threadStamp) row(identity discussionIdentity, excerpts map[string]string, scrub func(string) string) discussionRow {
	out := discussionRow{
		Path: scrub(t.Path), Subject: t.Subject, Side: t.Side, StartSide: t.StartSide,
		Line: t.Line, Start: t.Start, Original: t.Original, OriginalStart: t.OriginalStart,
		Resolved: t.Resolved, Outdated: t.Outdated, Replies: t.Count - 1,
		Opening: replySummary(t.Opening, identity, excerpts),
	}
	if t.Count > 1 {
		reply := replySummary(t.Latest, identity, excerpts)
		out.Last = &reply
	}
	if t.Opening.Number != "" {
		out.Link = fmt.Sprintf("https://github.com/%s/pull/%d#discussion_r%s", identity.Repo, identity.Number, t.Opening.Number)
	}
	return out
}

func selectedExcerpts(ctx context.Context, rows []threadStamp, viewer discussionViewer, read ThreadQuery, scrub func(string) string) (map[string]string, error) {
	var ids []string
	expected := map[string]commentStamp{}
	for _, row := range rows {
		for _, endpoint := range []commentStamp{row.Opening, row.Latest} {
			if _, seen := expected[endpoint.ID]; seen || endpoint.Minimized {
				continue
			}
			ids = append(ids, endpoint.ID)
			expected[endpoint.ID] = endpoint
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var data discussionBodies
	if err := read(ctx, discussionExcerptQuery, map[string]any{"ids": ids}, &data); err != nil {
		return nil, err
	}
	if data.Viewer != viewer || len(data.Nodes) != len(ids) {
		return nil, errDiscussionStale
	}
	out := map[string]string{}
	for _, row := range data.Nodes {
		got, err := row.stamp()
		if err != nil || got.Minimized || got != expected[got.ID] || row.Body == nil {
			return nil, errDiscussionStale
		}
		delete(expected, got.ID)
		safe := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, scrub(*row.Body))
		out[got.ID] = strings.Join(strings.Fields(safe), " ")
	}
	return out, nil
}

func orderedDiscussionFiles(counts map[string]discussionTotals) []discussionFile {
	files := make([]discussionFile, 0, len(counts))
	for path, entry := range counts {
		files = append(files, discussionFile{Path: path, Counts: entry})
	}
	slices.SortFunc(files, func(a, b discussionFile) int {
		return cmp.Or(cmp.Compare(b.Counts.CurrentOpen, a.Counts.CurrentOpen), cmp.Compare(b.Counts.Unresolved, a.Counts.Unresolved), cmp.Compare(a.Path, b.Path))
	})
	return files
}
