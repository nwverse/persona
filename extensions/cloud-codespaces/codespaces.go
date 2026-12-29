package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The adapter for GitHub Codespaces (REST API, https://docs.github.com/en/rest/codespaces). An account is one token
// ("default", or "name=token" lines); an instance id is the codespace's name. Only what GitHub's API says is used: a
// machine's cores come from the machines endpoint, never from its name.

const (
	defaultBaseURL = "https://api.github.com"
	apiVersion     = "2026-03-10"
	vendor         = "GitHub"
	offerID        = "free-2core"
	freeCores      = 2
	perPage        = 100
	maxPages       = 5
	listBudget     = 18 * time.Second
	readBudget     = 14 * time.Second
	writeBudget    = 40 * time.Second
	// GitHub's own ranges: an idle timeout of 5 to 240 minutes, a retention period of 0 to 30 days.
	minIdle, maxIdle, defaultIdle = 5, 240, 30
	minRetentionDays              = 1 // 0 would have GitHub delete the codespace the moment it stops
	maxRetentionDays              = 30
	defaultRetentionDays          = 7
	newPage                       = "https://github.com/codespaces/new"
)

// config is the adapter's setup.
type config struct {
	Tokens        string // the secret: one token, or "name=token" lines
	Repository    string // owner/repo new codespaces are created from; empty: nothing is offered
	Ref           string
	IdleMinutes   int
	RetentionDays int
	// NoPaymentMethod names the accounts of Tokens the user says have no payment method at GitHub: for those GitHub
	// blocks use when the included usage is used up instead of charging, which is what makes an offer free. It is said
	// account by account ("default" for a single token): an account that is not named is not assumed to be like one
	// that is.
	NoPaymentMethod []string
	// OrgBilled lets codespaces an organization pays for be started and created.
	OrgBilled bool
	BaseURL   string // tests only
	HTTP      *http.Client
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
	if _, err := cloudkit.JoinURL(a.base, "/user/codespaces", nil); err != nil {
		return nil, err
	}
	a.accounts = cloudkit.ParseNamedTokens(c.Tokens)
	if len(a.accounts) == 0 {
		return nil, cloudkit.NotSignedIn("No GitHub token is set up.")
	}
	if one, two, same := cloudkit.SameCredential(a.accounts); same {
		return nil, cloudkit.NotSignedIn("The accounts %s and %s hold the same GitHub token. Give each account its own token, once.", one, two)
	}
	for _, name := range c.NoPaymentMethod {
		if _, ok := tokenOf(a.accounts, name); !ok {
			return nil, cloudkit.Failed("The setting names %q as an account without a payment method, but no token is set up under that name.", strings.TrimSpace(name))
		}
	}
	for _, t := range a.accounts {
		if strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, cloudkit.NotSignedIn("The GitHub token of account %s is not usable.", t.Account)
		}
		a.byName[t.Account] = t.Token
	}
	if r := strings.TrimSpace(c.Repository); r != "" {
		owner, repo, ok := strings.Cut(r, "/")
		if !ok || owner == "" || repo == "" || strings.ContainsAny(r, " ?#\\") || strings.Contains(repo, "/") {
			return nil, cloudkit.Failed("The repository must be written owner/name.")
		}
	}
	if a.client == nil {
		a.client = cloudkit.NewHTTPClient(cloudkit.HTTPOptions{Timeout: 45 * time.Second})
	}
	a.c.IdleMinutes = clamp(c.IdleMinutes, minIdle, maxIdle, defaultIdle)
	a.c.RetentionDays = clamp(c.RetentionDays, minRetentionDays, maxRetentionDays, defaultRetentionDays)
	return a, nil
}

func tokenOf(accounts []cloudkit.NamedToken, name string) (string, bool) {
	for _, t := range accounts {
		if t.Account == strings.TrimSpace(name) {
			return t.Token, true
		}
	}
	return "", false
}

// noPaymentMethod reports whether the user said account has no payment method.
func (a *adapter) noPaymentMethod(account string) bool {
	return slices.ContainsFunc(a.c.NoPaymentMethod, func(n string) bool { return strings.TrimSpace(n) == account })
}

// clamp is v within lo..hi, and def when v is zero or negative (a setting left empty).
func clamp(v, lo, hi, def int) int {
	if v <= 0 {
		v = def
	}
	return min(max(v, lo), hi)
}

// SecretValues are the tokens.
func (a *adapter) SecretValues() []string {
	out := make([]string, 0, len(a.accounts))
	for _, t := range a.accounts {
		out = append(out, t.Token)
	}
	return out
}

// --- GitHub's JSON ---

type machine struct {
	Name     string `json:"name"`
	Display  string `json:"display_name"`
	OS       string `json:"operating_system"`
	Storage  int64  `json:"storage_in_bytes"`
	Memory   int64  `json:"memory_in_bytes"`
	CPUs     int    `json:"cpus"`
	Prebuild string `json:"prebuild_availability"`
}

type account struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type codespace struct {
	Name          string   `json:"name"`
	DisplayName   string   `json:"display_name"`
	State         string   `json:"state"`
	Owner         account  `json:"owner"`
	BillableOwner account  `json:"billable_owner"`
	Machine       *machine `json:"machine"`
	Repository    struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	GitStatus *struct {
		Ahead       int  `json:"ahead"`
		Unpushed    bool `json:"has_unpushed_changes"`
		Uncommitted bool `json:"has_uncommitted_changes"`
	} `json:"git_status"`
	Location    string `json:"location"`
	WebURL      string `json:"web_url"`
	IdleMinutes int    `json:"idle_timeout_minutes"`
	// RetentionMinutes is how long GitHub keeps the codespace once it stopped. 0 is "delete when it stops"; nil is
	// GitHub not saying.
	RetentionMinutes *int   `json:"retention_period_minutes"`
	RetentionExpires string `json:"retention_expires_at"`
	StopNotice       string `json:"last_known_stop_notice"`
}

// --- requests ---

func (a *adapter) token(acct wire.CloudAccountID) (string, error) {
	t, ok := a.byName[string(acct)]
	if !ok {
		return "", cloudkit.NotFound("No such GitHub account is set up.")
	}
	return t, nil
}

func (a *adapter) call(ctx context.Context, token, method, path string, q url.Values, body, out any) (int, error) {
	u, err := cloudkit.JoinURL(a.base, path, q)
	if err != nil {
		return 0, err
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, cloudkit.Failed("the request could not be made")
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return 0, cloudkit.Failed("the request could not be made")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cloudkit.Do(ctx, a.client, req)
	if err != nil {
		return 0, err
	}
	if !resp.OK() {
		return resp.Status, statusError(resp)
	}
	if out != nil {
		if err := resp.JSON(out); err != nil {
			return resp.Status, err
		}
	}
	return resp.Status, nil
}

// statusError classifies GitHub's errors: a 402 is the included usage or a spending limit used up (capacity); a 403
// or 429 that carries a rate limit's headers is rate_limited, not a refused token; another 403 is a token without the
// permission; the rest is the shared table.
func statusError(r *cloudkit.Response) error {
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(r.Body, &body)
	switch {
	case r.Status == http.StatusPaymentRequired:
		return cloudkit.Capacity("GitHub: the included Codespaces usage is used up, or a spending limit was reached. Nothing was started. %s", body.Message)
	case r.Status == http.StatusTooManyRequests,
		r.Status == http.StatusForbidden && (r.Header.Get("Retry-After") != "" || r.Header.Get("X-RateLimit-Remaining") == "0"):
		return cloudkit.RateLimited("GitHub asks to slow down. %s", body.Message)
	case r.Status == http.StatusForbidden:
		return cloudkit.NotSignedIn("GitHub refused the token for this: %s Check its Codespaces permissions in the extension's guide.", body.Message)
	case r.Status == http.StatusServiceUnavailable:
		return cloudkit.Capacity("GitHub Codespaces is not available right now. %s", body.Message)
	}
	return cloudkit.StatusError(vendor, r.Status, body.Message)
}

// --- mapping ---

// state maps GitHub's seventeen states; one it does not know, or cannot act on, is unknown.
func state(s string) wire.CloudInstanceState {
	switch s {
	case "Available":
		return wire.CloudInstanceStateRunning
	case "Shutdown", "Archived":
		return wire.CloudInstanceStateStopped
	case "Created", "Queued", "Provisioning", "Awaiting", "Starting", "Rebuilding", "Updating":
		return wire.CloudInstanceStateStarting
	case "ShuttingDown":
		return wire.CloudInstanceStateStopping
	case "Deleted":
		return wire.CloudInstanceStateTerminated
	}
	return wire.CloudInstanceStateUnknown
}

// orgBilled reports a codespace someone other than its owner pays for: an organization.
func (c codespace) orgBilled() bool {
	return c.BillableOwner.Login != "" && (c.BillableOwner.Type == "Organization" || !strings.EqualFold(c.BillableOwner.Login, c.Owner.Login))
}

// selfBilled reports that GitHub says the person themselves pays: a user, named, and the codespace's own owner where
// GitHub names one. A payer GitHub leaves out or does not type is not taken for the person.
func selfBilled(payer, owner account) bool {
	return payer.Type == "User" && payer.Login != "" && (owner.Login == "" || strings.EqualFold(payer.Login, owner.Login))
}

// deletedOnStop reports a codespace whose retention period is 0: GitHub deletes it as soon as it stops, with whatever
// is on it.
func (c codespace) deletedOnStop() bool { return c.RetentionMinutes != nil && *c.RetentionMinutes == 0 }

func spec(m *machine) *wire.CloudSpec {
	if m == nil {
		return nil
	}
	return &wire.CloudSpec{Size: m.Name, Cpu: float64(m.CPUs), MemoryMb: m.Memory >> 20, DiskGb: m.Storage >> 30, OS: m.OS}
}

func (a *adapter) instance(ctx context.Context, acct wire.CloudAccountID, c codespace) wire.CloudInstance {
	loc := cloudkit.Locale(ctx)
	in := wire.CloudInstance{Account: acct, ID: wire.CloudInstanceID(c.Name), DisplayName: c.DisplayName, State: state(c.State),
		Region: c.Location, Spec: spec(c.Machine), ConsoleURL: c.WebURL}
	var detail []string
	if c.Repository.FullName != "" {
		detail = append(detail, c.Repository.FullName)
	}
	if in.State == wire.CloudInstanceStateUnknown {
		detail = append(detail, cloudkit.T(loc, "GitHub says: ", "GitHub 报告的状态：")+c.State)
	}
	paidByOrg := c.orgBilled()
	switch {
	case paidByOrg:
		in.Billing = cloudkit.T(loc, "Paid for by the organization "+c.BillableOwner.Login+", not by your free allowance.",
			"由组织 "+c.BillableOwner.Login+" 付费，不走你的免费额度。")
		detail = append(detail, in.Billing)
	case !selfBilled(c.BillableOwner, c.Owner):
		// GitHub did not say who pays: nothing is said of the cost, which a card then shows as unknown.
	case a.noPaymentMethod(string(acct)):
		in.Billing = cloudkit.T(loc, "Uses your monthly included usage; you said this account has no payment method, so GitHub blocks it when that is used up instead of charging.",
			"使用你每月的免费额度；你已说明这个账号没有付款方式，所以额度用完后 GitHub 会停用而不是扣费。")
	default:
		in.Billing = cloudkit.T(loc, "Uses your monthly included usage, and GitHub charges your account beyond it if it has a payment method.",
			"使用你每月的免费额度；如果账号有付款方式，超出部分 GitHub 会扣费。")
	}
	if c.deletedOnStop() && in.State != wire.CloudInstanceStateTerminated {
		detail = append(detail, cloudkit.T(loc, "Its retention period is 0: stopping it deletes it at once, with any changes that were not pushed. So it is not stopped from here.",
			"它的保留期为 0：停止会立即删除它，包括没有推送的改动。所以这里不提供停止。"))
	}
	if c.StopNotice != "" && in.State == wire.CloudInstanceStateStopped {
		detail = append(detail, c.StopNotice)
	}
	in.StateDetail = strings.Join(detail, " · ")
	if t, err := time.Parse(time.RFC3339, c.RetentionExpires); err == nil {
		in.Lifecycle = &wire.CloudLifecycle{ExpiresAt: t}
	}
	switch in.State {
	case wire.CloudInstanceStateRunning:
		if !c.deletedOnStop() { // with a retention period of 0 a stop is a delete, which is asked for as one
			in.Actions = []wire.CloudActionKind{wire.CloudActionKindStop}
		}
	case wire.CloudInstanceStateStopped:
		// A codespace an organization pays for is listed, and started only when the user turned that on.
		if !paidByOrg || a.c.OrgBilled {
			in.Actions = []wire.CloudActionKind{wire.CloudActionKindStart}
		}
	}
	if in.ConsoleURL != "" && in.State != wire.CloudInstanceStateTerminated {
		in.Actions = append(in.Actions, wire.CloudActionKindConsole)
	}
	return in
}

// --- the Adapter ---

// list reads an account's codespaces. whole is false when it stopped at the page limit with more to read.
func (a *adapter) list(ctx context.Context, acct cloudkit.NamedToken) (all []codespace, whole bool, err error) {
	for page := 1; page <= maxPages; page++ {
		var out struct {
			Codespaces []codespace `json:"codespaces"`
		}
		q := url.Values{"per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page)}}
		if _, err := a.call(ctx, acct.Token, http.MethodGet, "/user/codespaces", q, nil, &out); err != nil {
			return nil, false, err
		}
		all = append(all, out.Codespaces...)
		if len(out.Codespaces) < perPage {
			return all, true, nil
		}
	}
	return all, false, nil
}

func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	var out []wire.CloudInstance
	var problems []string
	var last error
	for _, acct := range a.accounts {
		list, _, err := a.list(ctx, acct)
		if err != nil {
			problems, last = append(problems, acct.Account), err
			continue
		}
		for _, c := range list {
			out = append(out, a.instance(ctx, wire.CloudAccountID(acct.Account), c))
		}
	}
	if len(problems) == len(a.accounts) {
		return nil, nil, last
	}
	return out, problems, nil
}

func (a *adapter) get(ctx context.Context, ref wire.CloudInstanceRef) (codespace, string, error) {
	var c codespace
	token, err := a.token(ref.Account)
	if err != nil {
		return c, "", err
	}
	_, err = a.call(ctx, token, http.MethodGet, "/user/codespaces/"+url.PathEscape(string(ref.ID)), nil, nil, &c)
	return c, token, err
}

func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	c, _, err := a.get(ctx, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	return a.instance(ctx, ref.Account, c), nil
}

func (a *adapter) Action(ctx context.Context, act cloudkit.Action) (wire.CloudActionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	c, token, err := a.get(ctx, act.Ref)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	verb := ""
	switch act.Kind {
	case wire.CloudActionKindStart:
		if c.orgBilled() && !a.c.OrgBilled {
			return wire.CloudActionResult{Status: wire.CloudActionStatusRefused, Message: cloudkit.T(act.Locale,
				"This codespace is paid for by the organization "+c.BillableOwner.Login+". Turn on organization-paid codespaces in the extension's settings to start it.",
				"这个 Codespace 由组织 "+c.BillableOwner.Login+" 付费。要启动它，请先在扩展设置里允许使用组织付费的 Codespace。")}, nil
		}
		verb = "start"
	case wire.CloudActionKindStop:
		// Read again just now: a retention period that became 0 since the person agreed makes this stop a delete.
		if c.deletedOnStop() {
			return wire.CloudActionResult{Status: wire.CloudActionStatusRefused, Message: cloudkit.T(act.Locale,
				"This codespace's retention period is 0, so GitHub deletes it the moment it stops, with any changes that were not pushed. It was not stopped: delete it if that is what you want.",
				"这个 Codespace 的保留期为 0，停止的同时 GitHub 会删除它，包括没有推送的改动。没有停止：如果确实要这样，请用删除。")}, nil
		}
		verb = "stop"
	default:
		return wire.CloudActionResult{}, cloudkit.Unsupported("%s", cloudkit.T(act.Locale, "This action is not supported.", "不支持这个操作。"))
	}
	var after codespace
	if _, err := a.call(ctx, token, http.MethodPost, "/user/codespaces/"+url.PathEscape(string(act.Ref.ID))+"/"+verb, nil, nil, &after); err != nil {
		return wire.CloudActionResult{}, err
	}
	in := a.instance(ctx, act.Ref.Account, after)
	status := wire.CloudActionStatusAccepted
	if (verb == "start" && in.State == wire.CloudInstanceStateRunning) || (verb == "stop" && in.State == wire.CloudInstanceStateStopped) {
		status = wire.CloudActionStatusDone
	}
	return wire.CloudActionResult{Status: status, Instance: &in}, nil
}

func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, cloudkit.Unsupported("%s", cloudkit.T(cloudkit.Locale(ctx), "Codespaces have no snapshots.", "Codespace 没有快照。"))
}

// --- offers, create, delete ---

func (a *adapter) repoPath(rest string) string {
	owner, repo, _ := strings.Cut(strings.TrimSpace(a.c.Repository), "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/codespaces" + rest
}

// twoCore is the repository's machine with exactly two cores, as the machines endpoint says. GitHub's display names
// and machine names are not read for this.
func (a *adapter) twoCore(ctx context.Context, token string) (*machine, error) {
	var out struct {
		Machines []machine `json:"machines"`
	}
	q := url.Values{}
	if a.c.Ref != "" {
		q.Set("ref", a.c.Ref)
	}
	if _, err := a.call(ctx, token, http.MethodGet, a.repoPath("/machines"), q, nil, &out); err != nil {
		return nil, err
	}
	for i := range out.Machines {
		if out.Machines[i].CPUs == freeCores && out.Machines[i].Name != "" {
			return &out.Machines[i], nil
		}
	}
	return nil, nil
}

// Offers is one offer per account: a 2-core codespace of the configured repository. It is free only on the user's own
// word that the account has no payment method (GitHub then blocks instead of charging); otherwise its cost is unknown.
// Without a 2-core machine, or when an organization would pay, the offer is shown blocked; a larger machine is never
// offered instead.
func (a *adapter) Offers(ctx context.Context) ([]wire.CloudOffer, error) {
	if strings.TrimSpace(a.c.Repository) == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	loc := cloudkit.Locale(ctx)
	var out []wire.CloudOffer
	var last error
	for _, acct := range a.accounts {
		o := wire.CloudOffer{Account: wire.CloudAccountID(acct.Account), ID: offerID, Cost: wire.CloudCostUnknown,
			Title:           cloudkit.T(loc, "2-core codespace of ", "2 核 Codespace：") + a.c.Repository,
			IdleStopMinutes: a.c.IdleMinutes, ExpiresAfterMinutes: a.c.RetentionDays * 24 * 60, URL: newPage,
			Notes: []string{
				cloudkit.T(loc, "GitHub stops a codespace after 12 hours of running, even while it is in use.", "即使正在使用，GitHub 也会在连续运行 12 小时后停止 Codespace。"),
				cloudkit.T(loc, "Its disk counts against your monthly storage allowance for as long as it exists, also while stopped.", "只要它存在（包括停机时），磁盘就会占用每月的存储额度。"),
				cloudkit.T(loc, "GitHub puts a token for this repository inside the codespace.", "GitHub 会在 Codespace 里放入一个可访问这个仓库的令牌。"),
			}}
		m, err := a.twoCore(ctx, acct.Token)
		if err != nil {
			// The account is still shown, with why it could not be read, instead of going missing from the list.
			last = err
			o.Blocked = cloudkit.T(loc, "This account could not be read, so nothing is created in it: ", "无法读取这个账号，所以不在里面创建：") + cloudkit.AsError(err).Message
			out = append(out, o)
			continue
		}
		var pre struct {
			BillableOwner account `json:"billable_owner"`
		}
		_, perr := a.call(ctx, acct.Token, http.MethodGet, a.repoPath("/new"), nil, nil, &pre)
		switch {
		case m == nil:
			o.Blocked = cloudkit.T(loc, "GitHub offers no 2-core machine for this repository, and a larger one is not created for you.", "GitHub 没有为这个仓库提供 2 核机型，也不会替你创建更大的机型。")
		case perr != nil:
			o.Blocked = cloudkit.T(loc, "Who would pay for a codespace of this repository could not be read, so none is created: ", "无法确认这个仓库的 Codespace 由谁付费，所以不创建：") + cloudkit.AsError(perr).Message
		case pre.BillableOwner.Type == "Organization" && !a.c.OrgBilled:
			o.Blocked = cloudkit.T(loc, "A codespace of this repository is paid for by the organization "+pre.BillableOwner.Login+". Turn on organization-paid codespaces in the settings to use it.",
				"这个仓库的 Codespace 由组织 "+pre.BillableOwner.Login+" 付费。要使用它，请先在设置里允许组织付费的 Codespace。")
		case pre.BillableOwner.Type != "Organization" && !selfBilled(pre.BillableOwner, account{}):
			o.Blocked = cloudkit.T(loc, "GitHub did not say who would pay for a codespace of this repository, so none is created.", "GitHub 没有说明这个仓库的 Codespace 由谁付费，所以不创建。")
		}
		o.Spec = spec(m)
		switch {
		case pre.BillableOwner.Type == "Organization":
			o.Cost, o.CostDetail = wire.CloudCostPaid, cloudkit.T(loc, "Paid for by the organization "+pre.BillableOwner.Login+".", "由组织 "+pre.BillableOwner.Login+" 付费。")
		case !selfBilled(pre.BillableOwner, account{}):
			o.CostDetail = cloudkit.T(loc, "Unknown: GitHub did not say who would pay.", "未知：GitHub 没有说明由谁付费。")
		case a.noPaymentMethod(acct.Account):
			o.Cost = wire.CloudCostFree
			o.CostDetail = cloudkit.T(loc, "Uses your monthly included usage (2 core-hours per hour). You said this account has no payment method, so GitHub blocks use when it is used up instead of charging. What is left this month is unknown: GitHub's API does not report it to this token.",
				"使用你每月的免费额度（每小时消耗 2 个核时）。你已说明这个账号没有付款方式，所以额度用完后 GitHub 会停用而不是扣费。本月剩余额度未知：GitHub 的接口不向这个令牌报告。")
		default:
			o.CostDetail = cloudkit.T(loc, "Unknown: whether the account "+acct.Account+" has a payment method cannot be read, and with one GitHub charges once the included usage is used up. If it has none, name this account in the extension's settings.",
				"未知：无法读取账号 "+acct.Account+" 是否有付款方式；有的话，免费额度用完后 GitHub 会开始扣费。如果没有，请在扩展设置里写上这个账号。")
		}
		out = append(out, o)
	}
	if last != nil && !slices.ContainsFunc(out, func(o wire.CloudOffer) bool { return o.Spec != nil }) {
		return nil, last // no account could be read at all
	}
	return out, nil
}

// markerOf is the marker a codespace carries: the first word of its display name.
func markerOf(c codespace) string {
	first, _, _ := strings.Cut(c.DisplayName, " ")
	if strings.HasPrefix(first, cloudkit.MarkerPrefix) {
		return first
	}
	return ""
}

func (a *adapter) Managed(ctx context.Context, acct wire.CloudAccountID) ([]cloudkit.ManagedInstance, error) {
	token, err := a.token(acct)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	list, whole, err := a.list(ctx, cloudkit.NamedToken{Account: string(acct), Token: token})
	if err != nil {
		return nil, err
	}
	if !whole {
		// A marked codespace may be on a page that was not read: "none" would not be established.
		return nil, cloudkit.Failed("This account has more than %d codespaces, more than is read here.", perPage*maxPages)
	}
	var out []cloudkit.ManagedInstance
	for _, c := range list {
		if m := markerOf(c); m != "" && state(c.State) != wire.CloudInstanceStateTerminated {
			out = append(out, cloudkit.ManagedInstance{Marker: m, Instance: a.instance(ctx, acct, c)})
		}
	}
	return out, nil
}

// Create asks GitHub for a codespace of the 2-core machine the machines endpoint names now, with the idle timeout and
// retention period inside GitHub's ranges and without the extra repository permissions a devcontainer may ask for.
// What GitHub made is then held to what was asked: two cores, and not paid for by an organization unless that is on.
// When it is not, the codespace this answer named is returned with the error, and the Provider removes it.
func (a *adapter) Create(ctx context.Context, r cloudkit.CreateRequest) (wire.CloudInstance, error) {
	token, err := a.token(r.Account)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	m, err := a.twoCore(ctx, token)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	if m == nil {
		return wire.CloudInstance{}, cloudkit.Refused("GitHub offers no 2-core machine for this repository.")
	}
	display := r.Marker
	if r.Name != "" {
		display = cloudkit.OneLine(r.Marker+" "+r.Name, 48)
	}
	body := map[string]any{"machine": m.Name, "display_name": display, "idle_timeout_minutes": a.c.IdleMinutes,
		"retention_period_minutes": a.c.RetentionDays * 24 * 60, "multi_repo_permissions_opt_out": true}
	if a.c.Ref != "" {
		body["ref"] = a.c.Ref
	}
	var c codespace
	if status, err := a.call(ctx, token, http.MethodPost, a.repoPath(""), nil, body, &c); err != nil {
		if status == http.StatusServiceUnavailable {
			// GitHub only says "service unavailable" for a create, not that nothing was made: the outcome is unknown.
			return wire.CloudInstance{}, cloudkit.Failed("GitHub answered that the service is unavailable; whether the codespace was created is not known.")
		}
		return wire.CloudInstance{}, err
	}
	if c.Name == "" {
		return wire.CloudInstance{}, cloudkit.Failed("GitHub did not say which codespace it created.")
	}
	made := a.instance(ctx, r.Account, c)
	switch {
	case c.Machine == nil || c.Machine.CPUs != freeCores:
		return made, cloudkit.Failed("GitHub created a codespace that is not the 2-core machine that was asked for (%s).", fmt.Sprint(spec(c.Machine)))
	case c.orgBilled() && !a.c.OrgBilled:
		return made, cloudkit.Failed("GitHub created a codespace paid for by the organization %s, which is not turned on.", c.BillableOwner.Login)
	case r.Offer.Cost == wire.CloudCostFree && !selfBilled(c.BillableOwner, c.Owner):
		// The person agreed to a free codespace of their own; this one is paid for by someone else, or by nobody GitHub names.
		return made, cloudkit.Failed("GitHub created a codespace that you are not the one paying for (%q), where a free one of your own was agreed to.", c.BillableOwner.Login)
	case c.deletedOnStop():
		return made, cloudkit.Failed("GitHub created a codespace with a retention period of 0, which is deleted the moment it stops.")
	}
	return made, nil
}

// Deletion reads the codespace's own git status: uncommitted or unpushed changes are unsaved work. A clean status says
// nothing of files outside the repository, and no status at all is unknown.
func (a *adapter) Deletion(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudDeletion, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	loc := cloudkit.Locale(ctx)
	c, _, err := a.get(ctx, ref)
	if err != nil {
		return wire.CloudDeletion{}, err
	}
	out := wire.CloudDeletion{Unsaved: wire.CloudUnsavedUnknown, Warnings: []string{
		cloudkit.T(loc, "Files outside the repository, stashes and untracked files GitHub does not report are lost too.", "仓库之外的文件、暂存（stash）和 GitHub 未报告的未跟踪文件也会一起丢失。")}}
	switch g := c.GitStatus; {
	case g == nil:
		out.Detail = cloudkit.T(loc, "GitHub reports no git status for it.", "GitHub 没有报告它的 git 状态。")
	case g.Uncommitted || g.Unpushed || g.Ahead > 0:
		out.Unsaved = wire.CloudUnsavedYes
		var what []string
		if g.Uncommitted {
			what = append(what, cloudkit.T(loc, "uncommitted changes", "有未提交的改动"))
		}
		if g.Unpushed || g.Ahead > 0 {
			what = append(what, cloudkit.T(loc, strconv.Itoa(g.Ahead)+" commits not pushed", "有 "+strconv.Itoa(g.Ahead)+" 个提交没有推送"))
		}
		out.Detail = cloudkit.T(loc, "GitHub reports: ", "GitHub 报告：") + strings.Join(what, ", ")
	default:
		out.Unsaved = wire.CloudUnsavedNo
		out.Detail = cloudkit.T(loc, "GitHub reports nothing uncommitted or unpushed in its repository.", "GitHub 报告它的仓库里没有未提交或未推送的改动。")
	}
	return out, nil
}

func (a *adapter) Delete(ctx context.Context, ref wire.CloudInstanceRef, _ wire.CloudRequestID) (wire.CloudActionResult, error) {
	token, err := a.token(ref.Account)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	if _, err := a.call(ctx, token, http.MethodDelete, "/user/codespaces/"+url.PathEscape(string(ref.ID)), nil, nil, nil); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted}, nil
}
