package readtools

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	ReviewThreadsTool    = "github_review_threads"
	discussionPageSize   = 40
	discussionPages      = 8
	discussionDetailSize = 8
)

var (
	errDiscussionInput = errors.New("choose one pull request, a supported review section and its original continuation")
	errDiscussionData  = errors.New("GitHub returned incomplete or inconsistent review threads")
	errDiscussionLimit = errors.New("the review thread list exceeds the supported limit")
	errDiscussionStale = errors.New("the account, pull request, discussion or filter changed, start the review again")
)

// ThreadQuery executes only the connector's fixed, authenticated GraphQL
// reads. No query text or node ID is accepted from the model.
type ThreadQuery func(context.Context, string, map[string]any, any) error

type discussionArgs struct {
	repo, section, path, revision string
	number, offset                int
	excerpts                      bool
}

func parseDiscussionArgs(raw json.RawMessage, validRepo func(string) bool) (discussionArgs, error) {
	q := discussionArgs{section: "summary"}
	fields := map[string]any{
		"repo": &q.repo, "number": &q.number, "section": &q.section, "path": &q.path,
		"offset": &q.offset, "revision": &q.revision, "include_excerpts": &q.excerpts,
	}
	if !decodeReadFields(raw, 8192, fields) || !validRepo(q.repo) || len(q.repo) > 256 ||
		q.number < 1 || q.number > 2147483647 || q.offset < 0 || q.offset >= discussionPageSize*discussionPages ||
		fields["path"] == nil && !safeFileName(q.path) {
		return discussionArgs{}, errDiscussionInput
	}
	if q.offset != 0 || fields["revision"] == nil {
		if _, err := hex.DecodeString(q.revision); err != nil || len(q.revision) != 64 || strings.ToLower(q.revision) != q.revision {
			return discussionArgs{}, errDiscussionInput
		}
	}
	switch q.section {
	case "summary":
		if q.excerpts || q.offset != 0 {
			return discussionArgs{}, errDiscussionInput
		}
	case "files":
		if q.excerpts {
			return discussionArgs{}, errDiscussionInput
		}
	case "unresolved", "current", "outdated", "unanswered", "author_last", "other_last", "my_last", "resolved", "all":
	default:
		return discussionArgs{}, errDiscussionInput
	}
	return q, nil
}

const discussionMetadataQuery = `query ReviewThreadIndex($owner: String!, $name: String!, $number: Int!, $after: String) {
  viewer { id login }
  repository(owner: $owner, name: $name) {
    id nameWithOwner
    pullRequest(number: $number) {
      id number state baseRefOid headRefOid author { login }
      reviewThreads(first: 40, after: $after) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes {
          id path subjectType diffSide startDiffSide line startLine originalLine originalStartLine
          isResolved isOutdated
          opening: comments(first: 1) { totalCount nodes { ...ReviewEndpoint } }
          latest: comments(last: 1) { totalCount nodes { ...ReviewEndpoint } }
        }
      }
    }
  }
}
fragment ReviewEndpoint on PullRequestReviewComment {
  id fullDatabaseId createdAt updatedAt isMinimized author { login }
}`

const discussionExcerptQuery = `query ReviewThreadExcerpts($ids: [ID!]!) {
  viewer { id login }
  nodes(ids: $ids) {
    ... on PullRequestReviewComment {
      id fullDatabaseId createdAt updatedAt isMinimized author { login } bodyText
    }
  }
}`

type discussionActor struct {
	Login string `json:"login"`
}
type discussionViewer struct {
	ID    string `json:"id"`
	Login string `json:"login"`
}
type discussionComment struct {
	ID         string           `json:"id"`
	DatabaseID json.RawMessage  `json:"fullDatabaseId"`
	Author     *discussionActor `json:"author"`
	Created    time.Time        `json:"createdAt"`
	Updated    time.Time        `json:"updatedAt"`
	Minimized  *bool            `json:"isMinimized"`
}
type discussionEndpoint struct {
	Count *int                `json:"totalCount"`
	Nodes []discussionComment `json:"nodes"`
}
type discussionNode struct {
	ID            string             `json:"id"`
	Path          string             `json:"path"`
	Subject       string             `json:"subjectType"`
	Side          string             `json:"diffSide"`
	StartSide     string             `json:"startDiffSide"`
	Line          *int               `json:"line"`
	Start         *int               `json:"startLine"`
	Original      *int               `json:"originalLine"`
	OriginalStart *int               `json:"originalStartLine"`
	Resolved      *bool              `json:"isResolved"`
	Outdated      *bool              `json:"isOutdated"`
	Opening       discussionEndpoint `json:"opening"`
	Latest        discussionEndpoint `json:"latest"`
}

type discussionIndex struct {
	Viewer     discussionViewer `json:"viewer"`
	Repository struct {
		ID   string `json:"id"`
		Name string `json:"nameWithOwner"`
		Pull struct {
			ID      string           `json:"id"`
			Number  int              `json:"number"`
			State   string           `json:"state"`
			Head    string           `json:"headRefOid"`
			Base    string           `json:"baseRefOid"`
			Author  *discussionActor `json:"author"`
			Threads struct {
				Count *int             `json:"totalCount"`
				Nodes []discussionNode `json:"nodes"`
				Page  struct {
					More   *bool  `json:"hasNextPage"`
					Cursor string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"reviewThreads"`
		} `json:"pullRequest"`
	} `json:"repository"`
}

type discussionBodies struct {
	Viewer discussionViewer `json:"viewer"`
	Nodes  []struct {
		discussionComment
		Body *string `json:"bodyText"`
	} `json:"nodes"`
}
