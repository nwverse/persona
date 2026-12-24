package main

import (
	"context"
	"errors"
	"time"
)

// The to-do sync reads and writes only what it needs: an issue's identity, title, state and
// team. Descriptions and comments are never read here.
const syncIssueFields = `id identifier title url createdAt updatedAt trashed state { id name type } team { id key name }`

type syncIssue struct {
	ID         string                         `json:"id"`
	Identifier string                         `json:"identifier"`
	Title      string                         `json:"title"`
	URL        string                         `json:"url"`
	CreatedAt  string                         `json:"createdAt"`
	UpdatedAt  string                         `json:"updatedAt"`
	Trashed    bool                           `json:"trashed"`
	State      state                          `json:"state"`
	Team       struct{ ID, Key, Name string } `json:"team"`
}

const (
	syncPageSize = 50
	syncMaxPages = 20
)

const syncIssuesQuery = `query SyncIssues($filter: IssueFilter, $after: String) {
  organization { id }
  issues(first: 50, after: $after, filter: $filter, includeArchived: true, orderBy: createdAt) {
    nodes { ` + syncIssueFields + ` }
    pageInfo { hasNextPage endCursor }
  }
}`

// syncIssues reads every issue the filter matches and the workspace it was read from.
func (c *client) syncIssues(ctx context.Context, filter map[string]any) ([]syncIssue, string, error) {
	var all []syncIssue
	var org, cursor string
	for page := 0; page < syncMaxPages; page++ {
		var out struct {
			Organization struct{ ID string }   `json:"organization"`
			Issues       connection[syncIssue] `json:"issues"`
		}
		if err := c.call(ctx, syncIssuesQuery, map[string]any{"filter": filter, "after": nullable(cursor)}, &out); err != nil {
			return nil, "", err
		}
		org = out.Organization.ID
		all = append(all, out.Issues.Nodes...)
		if !out.Issues.PageInfo.HasNextPage || out.Issues.PageInfo.EndCursor == "" {
			return all, org, nil
		}
		cursor = out.Issues.PageInfo.EndCursor
	}
	return nil, "", errors.New("Linear returned too many issue pages for the to-do sync")
}

// syncByID reads linked issues in bounded batches; an issue that is gone is simply absent.
func (c *client) syncByID(ctx context.Context, ids []string) (map[string]syncIssue, string, error) {
	out := map[string]syncIssue{}
	org := ""
	for len(ids) > 0 {
		n := min(len(ids), syncPageSize)
		items, o, err := c.syncIssues(ctx, map[string]any{"id": map[string]any{"in": ids[:n]}})
		if err != nil {
			return nil, "", err
		}
		org = o
		for _, it := range items {
			out[it.ID] = it
		}
		ids = ids[n:]
	}
	return out, org, nil
}

// syncNew reads the top-level issues the key's owner created in a team since a moment.
func (c *client) syncNew(ctx context.Context, teamID string, since time.Time) ([]syncIssue, string, error) {
	return c.syncIssues(ctx, map[string]any{
		"team":      map[string]any{"id": map[string]any{"eq": teamID}},
		"creator":   map[string]any{"isMe": map[string]any{"eq": true}},
		"parent":    map[string]any{"null": true},
		"createdAt": map[string]any{"gte": since.UTC().Format(time.RFC3339)},
	})
}

const syncOrgQuery = `query SyncOrg { organization { id } }`

func (c *client) organization(ctx context.Context) (string, error) {
	var out struct {
		Organization struct{ ID string } `json:"organization"`
	}
	err := c.call(ctx, syncOrgQuery, nil, &out)
	if err == nil && out.Organization.ID == "" {
		err = errors.New("Linear did not name its workspace")
	}
	return out.Organization.ID, err
}

const syncIssueQuery = `query SyncIssue($id: String!) { issue(id: $id) { ` + syncIssueFields + ` } }`

// syncIssue reads one issue; errNotFound when Linear has none by that ID, or only a deleted one.
func (c *client) syncIssue(ctx context.Context, id string) (syncIssue, error) {
	var out struct {
		Issue *syncIssue `json:"issue"`
	}
	if err := c.call(ctx, syncIssueQuery, map[string]any{"id": id}, &out); err != nil {
		return syncIssue{}, err
	}
	if out.Issue == nil || out.Issue.ID == "" || out.Issue.Trashed {
		return syncIssue{}, errNotFound
	}
	return *out.Issue, nil
}

const syncCreateMutation = `mutation SyncCreate($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { ` + syncIssueFields + ` } } }`

// syncCreate creates an issue under an ID this extension chose, so a lost answer can be looked
// up and the same request can never make a second issue.
func (c *client) syncCreate(ctx context.Context, id, teamID, title, description string) (syncIssue, error) {
	var out struct {
		Create struct {
			Success bool      `json:"success"`
			Issue   syncIssue `json:"issue"`
		} `json:"issueCreate"`
	}
	input := map[string]any{"id": id, "teamId": teamID, "title": title, "description": description}
	if err := c.call(ctx, syncCreateMutation, map[string]any{"input": input}, &out); err != nil {
		return syncIssue{}, err
	}
	if !out.Create.Success {
		return syncIssue{}, errRejected
	}
	if out.Create.Issue.ID != id {
		return syncIssue{}, errors.New("Linear answered with another issue")
	}
	return out.Create.Issue, nil
}

const syncUpdateMutation = `mutation SyncUpdate($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success issue { ` + syncIssueFields + ` } } }`

func (c *client) syncUpdate(ctx context.Context, id string, input map[string]any) (syncIssue, error) {
	var out struct {
		Update struct {
			Success bool      `json:"success"`
			Issue   syncIssue `json:"issue"`
		} `json:"issueUpdate"`
	}
	if err := c.call(ctx, syncUpdateMutation, map[string]any{"id": id, "input": input}, &out); err != nil {
		return syncIssue{}, err
	}
	if !out.Update.Success {
		return syncIssue{}, errRejected
	}
	if out.Update.Issue.ID != id {
		return syncIssue{}, errors.New("Linear answered with another issue")
	}
	return out.Update.Issue, nil
}

const syncAttachMutation = `mutation SyncAttach($input: AttachmentCreateInput!) { attachmentCreate(input: $input) { success } }`

// syncAttach links an issue back to its to-do. Linear keeps one attachment per URL on an
// issue, so repeating it changes nothing.
func (c *client) syncAttach(ctx context.Context, issueID, url string) error {
	var out struct {
		Create struct {
			Success bool `json:"success"`
		} `json:"attachmentCreate"`
	}
	input := map[string]any{"issueId": issueID, "url": url, "title": "Persona"}
	if err := c.call(ctx, syncAttachMutation, map[string]any{"input": input}, &out); err != nil {
		return err
	}
	if !out.Create.Success {
		return errRejected
	}
	return nil
}

const syncRenamesQuery = `query SyncRenames($id: String!) { issue(id: $id) { history(first: 50) { nodes { createdAt toTitle actor { isMe } } } } }`

// renamedByMe reports whether the key's owner gave an issue the title it has. An older rename,
// one by an integration, or none on record counts as someone else's.
func (c *client) renamedByMe(ctx context.Context, id, title string) (bool, error) {
	var out struct {
		Issue *struct {
			History connection[struct {
				CreatedAt string `json:"createdAt"`
				ToTitle   string `json:"toTitle"`
				Actor     *struct {
					IsMe bool `json:"isMe"`
				} `json:"actor"`
			}] `json:"history"`
		} `json:"issue"`
	}
	if err := c.call(ctx, syncRenamesQuery, map[string]any{"id": id}, &out); err != nil || out.Issue == nil {
		return false, err
	}
	last, mine := "", false
	for _, h := range out.Issue.History.Nodes {
		if h.ToTitle != "" && h.CreatedAt > last {
			last, mine = h.CreatedAt, h.Actor != nil && h.Actor.IsMe && syncTitle(h.ToTitle) == title
		}
	}
	return mine, nil
}
