package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The adapter for Kibotos (REST API, https://docs.kibo.to/en/docs/api/ and https://api.kibo.to/v1/openapi.json). An
// account is one API key ("default", or "name=key" lines); an instance id is the workspace's id. Kibotos has no free
// allowance: the adapter lists, starts and stops what exists, and creates nothing.

const (
	defaultBaseURL = "https://api.kibo.to"
	vendor         = "Kibotos"
	dashboard      = "https://dash.kibo.to/"
	perPage        = 100
	maxPages       = 5
	listBudget     = 18 * time.Second
	readBudget     = 14 * time.Second
	writeBudget    = 28 * time.Second
	// Kibotos stops a started workspace after one hour unless the start says otherwise, and an organization's limit
	// is 86400 seconds by default.
	defaultRunSeconds = 3600
	maxRunSeconds     = 86400
)

type config struct {
	Keys       string
	RunSeconds int    // how long a started workspace runs before Kibotos stops it
	BaseURL    string // tests only
	HTTP       *http.Client
}

type adapter struct {
	c        config
	base     string
	client   *http.Client
	accounts []cloudkit.NamedToken
	byName   map[string]string
}

func newAdapter(c config) (cloudkit.Adapter, error) {
	a := &adapter{c: c, base: strings.TrimSpace(c.BaseURL), client: c.HTTP, byName: map[string]string{}}
	if a.base == "" {
		a.base = defaultBaseURL
	}
	if _, err := cloudkit.JoinURL(a.base, "/v1/workspaces", nil); err != nil {
		return nil, err
	}
	a.accounts = cloudkit.ParseNamedTokens(c.Keys)
	if len(a.accounts) == 0 {
		return nil, cloudkit.NotSignedIn("No Kibotos API key is set up.")
	}
	if one, two, same := cloudkit.SameCredential(a.accounts); same {
		return nil, cloudkit.NotSignedIn("The accounts %s and %s hold the same Kibotos API key. Give each account its own key, once.", one, two)
	}
	for _, t := range a.accounts {
		if strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, cloudkit.NotSignedIn("The Kibotos API key of account %s is not usable.", t.Account)
		}
		a.byName[t.Account] = t.Token
	}
	if a.c.RunSeconds <= 0 {
		a.c.RunSeconds = defaultRunSeconds
	}
	a.c.RunSeconds = min(a.c.RunSeconds, maxRunSeconds)
	if a.client == nil {
		a.client = cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: 30 * time.Second})
	}
	return a, nil
}

// SecretValues are the API keys.
func (a *adapter) SecretValues() []string {
	out := make([]string, 0, len(a.accounts))
	for _, t := range a.accounts {
		out = append(out, t.Token)
	}
	return out
}

// workspace is Kibotos's, as far as the adapter reads it.
type workspace struct {
	ID        string  `json:"id"`
	Name      *string `json:"name"`
	Zone      string  `json:"zone"`
	Status    string  `json:"status"`
	Resources struct {
		VCPUs     int   `json:"vcpus"`
		MemoryMiB int64 `json:"memory_mib"`
		DiskMiB   int64 `json:"disk_mib"`
	} `json:"resources"`
	Timeout *struct {
		Action    string `json:"action"`
		ExpiresAt string `json:"expires_at"`
	} `json:"timeout"`
	Failure *struct {
		Message string `json:"message"`
	} `json:"failure"`
}

func (a *adapter) key(acct wire.CloudAccountID) (string, error) {
	k, ok := a.byName[string(acct)]
	if !ok {
		return "", cloudkit.NotFound("No such Kibotos account is set up.")
	}
	return k, nil
}

func (a *adapter) call(ctx context.Context, key, method, path string, q url.Values, idem string, body, out any) error {
	u, err := cloudkit.JoinURL(a.base, path, q)
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return cloudkit.Failed("the request could not be made")
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return cloudkit.Failed("the request could not be made")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := cloudkit.Do(ctx, a.client, req)
	if err != nil {
		return err
	}
	if !resp.OK() {
		return statusError(resp)
	}
	if out != nil {
		return resp.JSON(out)
	}
	return nil
}

// statusError classifies by Kibotos's error code: a quota or a suspended organization is refused in its own words; no
// room, in a zone or in an organization's limits, is capacity; outcome_unknown stays a failure, since the request may
// have taken effect.
func statusError(r *cloudkit.Response) error {
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &body)
	code, msg := body.Error.Code, body.Error.Message
	switch code {
	case "quota_exceeded", "organization_suspended":
		return cloudkit.Refused("Kibotos (%s): %s", code, msg)
	case "permission_denied", "zone_not_permitted":
		return cloudkit.NotSignedIn("Kibotos: the API key may not do this (%s). %s", code, msg)
	case "resource_exhausted", "capacity_unavailable", "zone_unavailable", "storage_full":
		return cloudkit.Capacity("Kibotos (%s): %s", code, msg)
	case "rate_limited":
		return cloudkit.RateLimited("Kibotos asks to slow down. %s", msg)
	case "outcome_unknown":
		return cloudkit.Failed("Kibotos does not know whether the request took effect. %s", msg)
	}
	if r.Status == http.StatusUnauthorized {
		return cloudkit.NotSignedIn("Kibotos refused the API key (%s). Create a new one in its dashboard.", code)
	}
	return cloudkit.StatusError(vendor, r.Status, strings.TrimSpace(code+" "+msg))
}

// state maps Kibotos's eight statuses. failed and unknown, and one the adapter does not know, are unknown: its own
// documentation says to treat an unrecognised status as not ready.
func state(s string) wire.CloudInstanceState {
	switch s {
	case "available":
		return wire.CloudInstanceStateRunning
	case "stopped":
		return wire.CloudInstanceStateStopped
	case "creating", "starting":
		return wire.CloudInstanceStateStarting
	case "stopping":
		return wire.CloudInstanceStateStopping
	case "deleting":
		return wire.CloudInstanceStateTerminated
	}
	return wire.CloudInstanceStateUnknown
}

func (a *adapter) instance(ctx context.Context, acct wire.CloudAccountID, w workspace) wire.CloudInstance {
	loc := cloudkit.Locale(ctx)
	in := wire.CloudInstance{Account: acct, ID: wire.CloudInstanceID(w.ID), State: state(w.Status), Zone: w.Zone, ConsoleURL: dashboard,
		Spec: &wire.CloudSpec{Cpu: float64(w.Resources.VCPUs), MemoryMb: w.Resources.MemoryMiB, DiskGb: w.Resources.DiskMiB >> 10}}
	if w.Name != nil {
		in.DisplayName = *w.Name
	}
	in.Billing = cloudkit.T(loc, "Charged per second while it runs, and for its disk beyond 10 GiB also while it is stopped.", "运行时按秒计费；磁盘超过 10 GiB 的部分停机时也计费。")
	detail := []string{in.Billing}
	if in.State == wire.CloudInstanceStateUnknown {
		why := w.Status
		if w.Failure != nil && w.Failure.Message != "" {
			why += ": " + w.Failure.Message
		}
		detail = append(detail, cloudkit.T(loc, "Kibotos says: ", "Kibotos 报告的状态：")+why)
	}
	if w.Timeout != nil {
		if t, err := time.Parse(time.RFC3339, w.Timeout.ExpiresAt); err == nil {
			if w.Timeout.Action == "delete" {
				in.Lifecycle = &wire.CloudLifecycle{ExpiresAt: t}
			} else if in.State == wire.CloudInstanceStateRunning {
				detail = append(detail, cloudkit.T(loc, "Kibotos stops it at ", "Kibotos 将在此时间停止它：")+t.UTC().Format("2006-01-02 15:04 UTC"))
			}
		}
	}
	in.StateDetail = strings.Join(detail, " ")
	switch {
	case in.State == wire.CloudInstanceStateRunning:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStop, wire.CloudActionKindForceStop}
	case in.State == wire.CloudInstanceStateStopped, w.Status == "failed": // Kibotos starts a workspace from stopped or failed
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStart}
	}
	if in.State != wire.CloudInstanceStateTerminated {
		in.Actions = append(in.Actions, wire.CloudActionKindConsole)
	}
	return in
}

func (a *adapter) list(ctx context.Context, key string) ([]workspace, error) {
	var all []workspace
	token := ""
	for page := 0; page < maxPages; page++ {
		var out struct {
			Data []workspace `json:"data"`
			Next *string     `json:"next_page_token"`
		}
		q := url.Values{"limit": {strconv.Itoa(perPage)}}
		if token != "" {
			q.Set("page_token", token)
		}
		if err := a.call(ctx, key, http.MethodGet, "/v1/workspaces", q, "", nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Data...)
		if out.Next == nil || *out.Next == "" {
			break
		}
		token = *out.Next
	}
	return all, nil
}

func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	var out []wire.CloudInstance
	var problems []string
	var last error
	for _, acct := range a.accounts {
		list, err := a.list(ctx, acct.Token)
		if err != nil {
			problems, last = append(problems, acct.Account), err
			continue
		}
		for _, w := range list {
			out = append(out, a.instance(ctx, wire.CloudAccountID(acct.Account), w))
		}
	}
	if len(problems) == len(a.accounts) {
		return nil, nil, last
	}
	return out, problems, nil
}

func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	key, err := a.key(ref.Account)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	var w workspace
	if err := a.call(ctx, key, http.MethodGet, "/v1/workspaces/"+url.PathEscape(string(ref.ID)), nil, "", nil, &w); err != nil {
		return wire.CloudInstance{}, err
	}
	return a.instance(ctx, ref.Account, w), nil
}

// Action starts, stops or force-stops a workspace, with the hub's request id as Kibotos's Idempotency-Key. A start
// names how long the workspace runs, since Kibotos stops it after an hour otherwise (WorkspaceTimeoutInput: only
// seconds; its action is optional and "defaults to stop"); a force stop is Kibotos's stop
// "at once", after which recent writes may be lost.
func (a *adapter) Action(ctx context.Context, act cloudkit.Action) (wire.CloudActionResult, error) {
	key, err := a.key(act.Ref.Account)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	verb, body := "", map[string]any{}
	switch act.Kind {
	case wire.CloudActionKindStart:
		// Only how long it runs is named. What happens when that time is up is left to Kibotos, whose own default is
		// to stop: its description does not say whether naming an action here would replace one the workspace has.
		verb, body = "start", map[string]any{"timeout": map[string]any{"seconds": a.c.RunSeconds}}
	case wire.CloudActionKindStop:
		verb = "stop"
	case wire.CloudActionKindForceStop:
		verb, body = "stop", map[string]any{"force": true}
	default:
		return wire.CloudActionResult{}, cloudkit.Unsupported("%s", cloudkit.T(act.Locale, "This action is not supported.", "不支持这个操作。"))
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	var w workspace
	if err := a.call(ctx, key, http.MethodPost, "/v1/workspaces/"+url.PathEscape(string(act.Ref.ID))+"/"+verb, nil, string(act.RequestID), body, &w); err != nil {
		return wire.CloudActionResult{}, err
	}
	res := wire.CloudActionResult{Status: wire.CloudActionStatusAccepted}
	if w.ID == string(act.Ref.ID) {
		in := a.instance(ctx, act.Ref.Account, w)
		res.Instance = &in
	}
	return res, nil
}

func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, cloudkit.Unsupported("%s", cloudkit.T(cloudkit.Locale(ctx), "Kibotos workspaces have no snapshots here.", "这里不管理 Kibotos 工作区的快照。"))
}

// Offers says what a new workspace would be: paid, and not created from here. Kibotos publishes no free allowance
// and its API has no call for usage or quota, so there is nothing to read that would make an offer free.
func (a *adapter) Offers(ctx context.Context) ([]wire.CloudOffer, error) {
	loc := cloudkit.Locale(ctx)
	var out []wire.CloudOffer
	for _, acct := range a.accounts {
		out = append(out, wire.CloudOffer{Account: wire.CloudAccountID(acct.Account), ID: "workspace", Cost: wire.CloudCostPaid, URL: dashboard,
			Title:      cloudkit.T(loc, "Kibotos workspace", "Kibotos 工作区"),
			CostDetail: cloudkit.T(loc, "Kibotos charges per second while a workspace runs and for its disk beyond 10 GiB. It publishes no free allowance, and its API has no call that reports usage.", "Kibotos 按秒对运行中的工作区计费，磁盘超过 10 GiB 的部分也计费。官方没有公布免费额度，接口也没有用量查询。"),
			Blocked:    cloudkit.T(loc, "A Kibotos workspace is paid, so Persona does not create one. Create it in Kibotos's dashboard; it then shows here.", "Kibotos 工作区是付费的，所以 Persona 不代为创建。请在 Kibotos 控制台创建，之后会显示在这里。"),
		})
	}
	return out, nil
}
