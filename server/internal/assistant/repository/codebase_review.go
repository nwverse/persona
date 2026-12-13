package repository

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// CodebaseReview reads a merge request from a Codebase-style forge that exposes the GitLab v4 merge-request route
// (GET /api/v4/projects/:id/merge_requests/:iid, :id the URL-encoded project path). The route and JSON shapes follow
// GitLab's, but the forge authenticates the read with the X-Code-User-JWT header rather than PRIVATE-TOKEN; token is
// sent in that header when set. The generic "git" identity owns a /merge_requests/ link without the GitLab /-/
// separator. States map like GitLab's: opened and locked are open, closed and merged their own. The answer must name
// the same merge request (iid and web_url), or it is inconclusive. Errors are *CheckError: authentication,
// unavailable (missing or hidden), rate_limited, network, timeout, inconclusive.
func (c Checker) CodebaseReview(ctx context.Context, id Identity, link TaskLink, token string) (ReviewStatus, error) {
	if id.Provider != Generic || link.Kind != "pull_request" || link.Number == "" {
		return ReviewStatus{}, &CheckError{"inconclusive"}
	}
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	endpoint := id.InstanceURL + "/api/v4/projects/" + url.PathEscape(id.Path) + "/merge_requests/" + link.Number
	// Canonical MIME key: the Codebase CLI spells the same header X-Code-User-JWT; HTTP header names are
	// case-insensitive and the transport writes the canonical form.
	var header http.Header
	if token != "" {
		header = http.Header{"X-Code-User-Jwt": {token}}
	}
	raw, err := c.getJSON(ctx, id, endpoint, header)
	if err != nil {
		return ReviewStatus{}, err
	}
	var mr struct {
		IID             int64     `json:"iid"`
		State           string    `json:"state"`
		Draft           *bool     `json:"draft"`
		WorkInProgress  bool      `json:"work_in_progress"`
		WebURL          string    `json:"web_url"`
		SHA             string    `json:"sha"`
		MergeCommitSHA  *string   `json:"merge_commit_sha"`
		SquashCommitSHA *string   `json:"squash_commit_sha"`
		MergedAt        time.Time `json:"merged_at"`
		ClosedAt        time.Time `json:"closed_at"`
	}
	if json.Unmarshal(raw, &mr) != nil || strconv.FormatInt(mr.IID, 10) != link.Number {
		return ReviewStatus{}, &CheckError{"inconclusive"}
	}
	if web, got, err := ParseTaskLink(mr.WebURL); err != nil || web != id || got.Kind != link.Kind || got.Number != link.Number {
		return ReviewStatus{}, &CheckError{"inconclusive"}
	}
	head := commitID(mr.SHA)
	switch mr.State {
	case "opened", "locked":
		status := ReviewStatus{State: ReviewOpen, HeadSHA: head}
		if mr.Draft != nil {
			status.Draft, status.DraftKnown = *mr.Draft, true
		} else if mr.WorkInProgress {
			status.Draft, status.DraftKnown = true, true
		}
		return status, nil
	case "closed":
		return ReviewStatus{State: ReviewClosed, HeadSHA: head, TerminalAt: mr.ClosedAt}, nil
	case "merged":
		return ReviewStatus{State: ReviewMerged, HeadSHA: head,
			MergeCommit: cmp.Or(deref(mr.MergeCommitSHA), deref(mr.SquashCommitSHA)), TerminalAt: mr.MergedAt}, nil
	}
	return ReviewStatus{}, &CheckError{"inconclusive"}
}
