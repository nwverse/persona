package repositorywire

import (
	"bytes"
	"encoding/json"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	MethodRepoAdapterInventory = "repo.adapter.inventory"
	MethodRepoAdapterCall      = "repo.adapter.call"
	AdapterProtocolVersion     = 1
)

type AdapterCapability string

const (
	AdapterCapabilityPRStatus AdapterCapability = "pr_status"
	AdapterCapabilityPRRead   AdapterCapability = "pr_read"
	AdapterCapabilityBranches AdapterCapability = "branches"
	AdapterCapabilityCommits  AdapterCapability = "commits"
	AdapterCapabilityIssues   AdapterCapability = "issues"
	AdapterCapabilityFiles    AdapterCapability = "files"
	AdapterCapabilityWorktree AdapterCapability = "worktree"
)

type AdapterOp string

const (
	AdapterOpRepoGet         AdapterOp = "repo.get"
	AdapterOpLinkResolve     AdapterOp = "link.resolve"
	AdapterOpPRGet           AdapterOp = "pr.get"
	AdapterOpPRComments      AdapterOp = "pr.comments"
	AdapterOpPRList          AdapterOp = "pr.list"
	AdapterOpBranchList      AdapterOp = "branch.list"
	AdapterOpBranchGet       AdapterOp = "branch.get"
	AdapterOpCommitList      AdapterOp = "commit.list"
	AdapterOpCommitGet       AdapterOp = "commit.get"
	AdapterOpIssueList       AdapterOp = "issue.list"
	AdapterOpIssueGet        AdapterOp = "issue.get"
	AdapterOpIssueComments   AdapterOp = "issue.comments"
	AdapterOpTreeList        AdapterOp = "tree.list"
	AdapterOpFileGet         AdapterOp = "file.get"
	AdapterOpWorktreePrepare AdapterOp = "worktree.prepare"
)

// An empty capability marks an operation every adapter supports.
var adapterOpCapabilities = map[AdapterOp]AdapterCapability{
	AdapterOpRepoGet: "", AdapterOpLinkResolve: "",
	AdapterOpPRGet:  AdapterCapabilityPRStatus,
	AdapterOpPRList: AdapterCapabilityPRRead, AdapterOpPRComments: AdapterCapabilityPRRead,
	AdapterOpBranchList: AdapterCapabilityBranches, AdapterOpBranchGet: AdapterCapabilityBranches,
	AdapterOpCommitList: AdapterCapabilityCommits, AdapterOpCommitGet: AdapterCapabilityCommits,
	AdapterOpIssueList: AdapterCapabilityIssues, AdapterOpIssueGet: AdapterCapabilityIssues, AdapterOpIssueComments: AdapterCapabilityIssues,
	AdapterOpTreeList: AdapterCapabilityFiles, AdapterOpFileGet: AdapterCapabilityFiles,
	AdapterOpWorktreePrepare: AdapterCapabilityWorktree,
}

func (c AdapterCapability) Valid() bool {
	if c == "" {
		return false
	}
	for _, known := range adapterOpCapabilities {
		if known == c {
			return true
		}
	}
	return false
}

type AdapterID string

type AdapterState string

// AdapterAvailable means the node loaded the adapter's registration. Sign-in is checked by calls.
const AdapterAvailable AdapterState = "available"

// AdapterInfo is the public inventory of a registration. The executable and its arguments stay on the node.
type AdapterInfo struct {
	ID           AdapterID           `json:"id"`
	Name         string              `json:"name"`
	Hosts        []string            `json:"hosts"`
	Capabilities []AdapterCapability `json:"capabilities"`
	LinkKinds    []LinkLabel         `json:"link_kinds"`
	State        AdapterState        `json:"state"`
}

func (info AdapterInfo) Allows(op AdapterOp) bool {
	capability, ok := adapterOpCapabilities[op]
	return ok && (capability == "" || slices.Contains(info.Capabilities, capability))
}

// ValidAdapterHost accepts exact DNS hostnames and reserves the built-in providers and their aliases.
func ValidAdapterHost(host string) bool {
	switch host {
	case "github.com", "www.github.com", "api.github.com", "ssh.github.com", "gitlab.com", "altssh.gitlab.com":
		return false
	}
	return validDNSHost(host) && !numericFinalLabel(host)
}

type AdapterInventoryResponse struct {
	Adapters []AdapterInfo `json:"adapters"`
}

type AdapterCallRequest struct {
	AdapterID AdapterID       `json:"adapter_id"`
	Op        AdapterOp       `json:"op"`
	Params    json.RawMessage `json:"params"`
}

// AdapterCommandRequest is the JSON sent to the local process on stdin.
type AdapterCommandRequest struct {
	Version int             `json:"version"`
	Op      AdapterOp       `json:"op"`
	Params  json.RawMessage `json:"params"`
}

// AdapterCallResponse carries data on success and a structured error on failure.
type AdapterCallResponse struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error *AdapterError   `json:"error,omitempty"`
}

type AdapterErrorCode string

const (
	AdapterErrorNotFound      AdapterErrorCode = "not_found"
	AdapterErrorNotSignedIn   AdapterErrorCode = "not_signed_in"
	AdapterErrorRefused       AdapterErrorCode = "refused"
	AdapterErrorUnsupported   AdapterErrorCode = "unsupported"
	AdapterErrorInvalidParams AdapterErrorCode = "invalid_params"
	AdapterErrorFailed        AdapterErrorCode = "failed"
)

func (c AdapterErrorCode) Valid() bool {
	switch c {
	case AdapterErrorNotFound, AdapterErrorNotSignedIn, AdapterErrorRefused, AdapterErrorUnsupported, AdapterErrorInvalidParams, AdapterErrorFailed:
		return true
	}
	return false
}

type AdapterError struct {
	Code    AdapterErrorCode `json:"code"`
	Message string           `json:"message"`
}

type AdapterRepoGetParams struct {
	URL   string `json:"url"`
	Check bool   `json:"check"`
}

type AdapterRepoGetResult struct {
	InstanceURL   string `json:"instance_url"`
	Path          string `json:"path"`
	CanonicalURL  string `json:"canonical_url"`
	CloneURL      string `json:"clone_url,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
	HeadSHA       string `json:"head_sha,omitempty"`
	Visibility    string `json:"visibility,omitempty"`
	Archived      bool   `json:"archived,omitempty"`
}

type AdapterLinkResolveParams struct {
	Repo   Identity `json:"repo"`
	URL    string   `json:"url,omitempty"`
	Kind   string   `json:"kind,omitempty"`
	Number string   `json:"number,omitempty"`
}

type AdapterLinkResolveResult struct {
	Kind         string `json:"kind"`
	Number       string `json:"number"`
	CanonicalURL string `json:"canonical_url"`
	Title        string `json:"title,omitempty"`
	State        string `json:"state,omitempty"`
}

type AdapterPRGetParams struct {
	Repo    Identity `json:"repo"`
	URL     string   `json:"url,omitempty"`
	Number  string   `json:"number,omitempty"`
	HeadRef string   `json:"head_ref,omitempty"`
}

type AdapterPRGetResult struct {
	Number         string           `json:"number"`
	CanonicalURL   string           `json:"canonical_url"`
	Title          string           `json:"title,omitempty"`
	Body           string           `json:"body,omitempty"`
	Truncated      bool             `json:"truncated"`
	State          string           `json:"state"`
	Draft          bool             `json:"draft"`
	Author         string           `json:"author,omitempty"`
	ViewerIsAuthor bool             `json:"viewer_is_author"`
	HeadRef        string           `json:"head_ref,omitempty"`
	HeadSHA        string           `json:"head_sha,omitempty"`
	BaseRef        string           `json:"base_ref,omitempty"`
	MergeCommit    string           `json:"merge_commit,omitempty"`
	Mergeable      string           `json:"mergeable,omitempty"`
	ReviewState    string           `json:"review_state,omitempty"`
	CIState        string           `json:"ci_state,omitempty"`
	CIChecks       []AdapterCICheck `json:"ci_checks,omitempty"`
	Stats          *AdapterPRStats  `json:"stats,omitempty"`
	UpdatedAt      string           `json:"updated_at,omitempty"`
	MergedAt       string           `json:"merged_at,omitempty"`
}

type AdapterCICheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	URL    string `json:"url,omitempty"`
}

type AdapterPRStats struct {
	Additions     int `json:"additions"`
	Deletions     int `json:"deletions"`
	FilesChanged  int `json:"files_changed"`
	CommentsCount int `json:"comments_count"`
}

type AdapterPRCommentsParams struct {
	Repo           Identity `json:"repo"`
	Number         string   `json:"number"`
	UnresolvedOnly bool     `json:"unresolved_only,omitempty"`
	Limit          int      `json:"limit,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
}

type AdapterPRCommentsResult struct {
	Items      []AdapterPRComment `json:"items"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

type AdapterPRCommentID string

type AdapterPRComment struct {
	ID        AdapterPRCommentID `json:"id"`
	Kind      string             `json:"kind"`
	Author    string             `json:"author,omitempty"`
	Body      string             `json:"body"`
	Truncated bool               `json:"truncated"`
	Path      string             `json:"path,omitempty"`
	Line      int                `json:"line,omitempty"`
	Resolved  *bool              `json:"resolved,omitempty"`
	CreatedAt string             `json:"created_at,omitempty"`
	URL       string             `json:"url,omitempty"`
}

// AdapterObject checks the shared requirement that params and successful data are JSON objects.
func AdapterObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && json.Valid(raw)
}

// CheckAdapterData validates and compacts the core v1 results. Reserved operations currently have an object result.
func CheckAdapterData(info AdapterInfo, req AdapterCallRequest, data json.RawMessage) (json.RawMessage, error) {
	if !AdapterObject(data) {
		return nil, &AnswerError{"data is not an object"}
	}
	switch req.Op {
	case AdapterOpRepoGet:
		return checkedAdapterData(data, func(out *AdapterRepoGetResult) error { return checkAdapterRepo(info, out) })
	case AdapterOpLinkResolve:
		var in AdapterLinkResolveParams
		if err := json.Unmarshal(req.Params, &in); err != nil {
			return nil, &AnswerError{"invalid link.resolve params"}
		}
		return checkedAdapterData(data, func(out *AdapterLinkResolveResult) error { return checkAdapterLink(info, in, out) })
	case AdapterOpPRGet:
		var in AdapterPRGetParams
		if err := json.Unmarshal(req.Params, &in); err != nil {
			return nil, &AnswerError{"invalid pr.get params"}
		}
		return checkedAdapterData(data, func(out *AdapterPRGetResult) error { return checkAdapterPR(info, in, out) })
	case AdapterOpPRComments:
		return checkedAdapterData(data, checkAdapterComments)
	default:
		if _, ok := adapterOpCapabilities[req.Op]; !ok {
			return nil, &AnswerError{"unknown adapter operation"}
		}
		return data, nil
	}
}

func checkedAdapterData[T any](data json.RawMessage, check func(*T) error) (json.RawMessage, error) {
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, &AnswerError{"invalid result fields"}
	}
	if err := check(&out); err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func checkAdapterRepo(info AdapterInfo, out *AdapterRepoGetResult) error {
	parsed, err := CheckParseAnswer(adapterProviderInfo(info), ParseAnswer{
		InstanceURL: out.InstanceURL, Path: out.Path, CanonicalURL: out.CanonicalURL,
		CloneURL: out.CloneURL, DisplayName: out.DisplayName,
	})
	if err == nil {
		out.DisplayName = parsed.DisplayName
	}
	return err
}

func adapterProviderInfo(info AdapterInfo) ProviderInfo {
	return ProviderInfo{ID: NodeAdapterProvider(string(info.ID)), Name: info.Name, Hosts: info.Hosts}
}

func checkAdapterLink(info AdapterInfo, in AdapterLinkResolveParams, out *AdapterLinkResolveResult) error {
	if (out.Kind != "issue" && out.Kind != "pull_request") ||
		(in.Kind != "" && in.Kind != out.Kind) || (in.Number != "" && in.Number != out.Number) ||
		(out.State != "" && !adapterLinkState(out.State)) {
		return &AnswerError{"invalid link kind, selector or state"}
	}
	if err := checkAdapterLinkAddress(info, in.Repo, out.Number, out.CanonicalURL); err != nil {
		return err
	}
	out.Title = clipAdapterText(OneLine(out.Title, 1024), 1024)
	return nil
}

func checkAdapterPR(info AdapterInfo, in AdapterPRGetParams, out *AdapterPRGetResult) error {
	if !adapterLinkState(out.State) || (in.Number != "" && in.Number != out.Number) ||
		(in.HeadRef != "" && in.HeadRef != out.HeadRef) {
		return &AnswerError{"invalid pull request selector or state"}
	}
	if err := checkAdapterLinkAddress(info, in.Repo, out.Number, out.CanonicalURL); err != nil {
		return err
	}
	out.Body = truncateAdapterBody(out.Body, 4<<10, &out.Truncated)
	return normalizeAdapterTimes(&out.UpdatedAt, &out.MergedAt)
}

func checkAdapterLinkAddress(info AdapterInfo, repo Identity, number, link string) error {
	if _, err := CheckParseAnswer(adapterProviderInfo(info), ParseAnswer{
		InstanceURL: repo.InstanceURL, Path: repo.Path, CanonicalURL: repo.CanonicalURL,
	}); err != nil {
		return err
	}
	if !LinkNumber(number) || !UnderRepository(repo, link) {
		return &AnswerError{"invalid link number or canonical URL"}
	}
	return nil
}

func adapterLinkState(state string) bool {
	return state == "open" || state == "closed" || state == "merged"
}

func checkAdapterComments(out *AdapterPRCommentsResult) error {
	if out.Items == nil {
		return &AnswerError{"comments are missing"}
	}
	for i := range out.Items {
		item := &out.Items[i]
		if item.ID == "" || (item.Kind != "comment" && item.Kind != "review" && item.Kind != "review_inline") {
			return &AnswerError{"invalid comment id or kind"}
		}
		item.Body = truncateAdapterBody(item.Body, 2<<10, &item.Truncated)
		if err := normalizeAdapterTimes(&item.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAdapterTimes(fields ...*string) error {
	for _, field := range fields {
		if *field == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, *field)
		if err != nil {
			return &AnswerError{"invalid RFC 3339 timestamp"}
		}
		*field = t.UTC().Format(time.RFC3339Nano)
	}
	return nil
}

func truncateAdapterBody(body string, limit int, truncated *bool) string {
	if len(body) > limit {
		*truncated = true
		return clipAdapterText(body, limit)
	}
	return body
}

func clipAdapterText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
