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

// The adapter for InstaBox (REST API, https://instabox.sh/docs/api.md and https://api.instabox.sh/v1/openapi.json).
// An account is one API key ("default", or "name=key" lines); an instance id is the sandbox's id. Changes are
// InstaBox operations: a start, stop, create or delete answers at once and the sandbox's state says the rest.

const (
	defaultBaseURL = "https://api.instabox.sh"
	vendor         = "InstaBox"
	dashboard      = "https://dashboard.instabox.sh/"
	billingPage    = "https://dashboard.instabox.sh/billing"
	markerKey      = "persona"
	perPage        = 100
	maxPages       = 5
	listBudget     = 18 * time.Second
	readBudget     = 14 * time.Second
	writeBudget    = 28 * time.Second
	// freeIdlePauseMinutes is the free plan's fixed idle pause (Machine.free in the API description).
	freeIdlePauseMinutes = 30
)

// config is the adapter's setup.
type config struct {
	Keys     string // the secret: one API key, or "name=key" lines
	Org      string // the org new sandboxes are created in; empty: the key's personal org
	Template string // the template a new sandbox starts from
	// AllowDomains, when set, is the only place a new sandbox may connect to (InstaBox's network policy).
	AllowDomains []string
	BaseURL      string // tests only
	HTTP         *http.Client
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
	if _, err := cloudkit.JoinURL(a.base, "/v1/machines", nil); err != nil {
		return nil, err
	}
	a.accounts = cloudkit.ParseNamedTokens(c.Keys)
	if len(a.accounts) == 0 {
		return nil, cloudkit.NotSignedIn("No InstaBox API key is set up.")
	}
	if one, two, same := cloudkit.SameCredential(a.accounts); same {
		return nil, cloudkit.NotSignedIn("The accounts %s and %s hold the same InstaBox API key. Give each account its own key, once.", one, two)
	}
	for _, t := range a.accounts {
		if strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, cloudkit.NotSignedIn("The InstaBox API key of account %s is not usable.", t.Account)
		}
		a.byName[t.Account] = t.Token
	}
	if a.c.Template = strings.TrimSpace(c.Template); a.c.Template == "" {
		a.c.Template = "agent-browser"
	}
	a.c.AllowDomains = cloudkit.CleanList(c.AllowDomains)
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

// CreateIsIdempotent: InstaBox takes the hub's request id as its Idempotency-Key and answers a repeated create with
// the first one's operation (kept 7 days), so a create whose outcome is unknown is sent again (cloudkit.Resender).
func (a *adapter) CreateIsIdempotent() bool { return true }

// --- InstaBox's JSON ---

type machineSpec struct {
	VCPUs   int   `json:"vcpus"`
	MemMiB  int64 `json:"memMiB"`
	DiskGiB int64 `json:"persistentDiskGiB"`
}

type machine struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	State    string            `json:"state"`
	Spec     machineSpec       `json:"spec"`
	Free     bool              `json:"free"`
	OrgID    string            `json:"orgId"`
	Metadata map[string]string `json:"metadata"`
	DeleteAt string            `json:"deleteAt"`
	Cooldown string            `json:"cooldownUntil"`
	CIJob    json.RawMessage   `json:"ciJob"`
	Template struct {
		ID string `json:"id"`
	} `json:"template"`
	LastError *struct {
		Message string `json:"message"`
	} `json:"lastError"`
}

type org struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Tier          string        `json:"tier"`
	Personal      bool          `json:"personal"`
	CardRequired  bool          `json:"cardRequired"`
	CardMissingAt string        `json:"cardMissingAt"`
	DisabledAt    string        `json:"disabledAt"`
	AllowedSpecs  []machineSpec `json:"allowedSpecs"`
	Limits        *struct {
		MaxMachines      int     `json:"maxMachines"`
		FreeSandboxHours float64 `json:"freeSandboxHours"`
	} `json:"limits"`
	Usage *struct {
		Machines         int     `json:"machines"`
		FreeSandboxHours float64 `json:"freeSandboxHours"`
	} `json:"usage"`
}

type operation struct {
	ID        string `json:"id"`
	MachineID string `json:"machineId"`
	State     string `json:"state"`
}

// --- requests ---

func (a *adapter) key(acct wire.CloudAccountID) (string, error) {
	k, ok := a.byName[string(acct)]
	if !ok {
		return "", cloudkit.NotFound("No such InstaBox account is set up.")
	}
	return k, nil
}

func (a *adapter) call(ctx context.Context, key, method, path string, q url.Values, header map[string]string, body, out any) error {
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
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Accept", "application/json")
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header.Set(k, v)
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

// statusError classifies by InstaBox's error code, never by its message: a credential problem is not_signed_in; a
// missing scope too, naming the scope; anything that asks for money or a card is refused, with InstaBox's own words, so
// nothing is upgraded on the way; a limit or no room is capacity; a rate limit is rate_limited.
func statusError(r *cloudkit.Response) error {
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &body)
	code, msg := body.Error.Code, body.Error.Message
	switch {
	case r.Status == http.StatusUnauthorized:
		return cloudkit.NotSignedIn("InstaBox refused the API key (%s). Create a new one in its dashboard.", code)
	case code == "missing_scope" || code == "insufficient_scope" || code == "permission_denied":
		return cloudkit.NotSignedIn("InstaBox: the API key may not do this (%s). %s", code, msg)
	case r.Status == http.StatusPaymentRequired || code == "card_required" || code == "template_not_allowed" || code == "spec_not_allowed":
		return cloudkit.Refused("InstaBox would not do this without a card, a plan or another size (%s): %s Nothing was changed, and nothing is upgraded for you.", code, msg)
	case code == "rate_limited":
		return cloudkit.RateLimited("InstaBox asks to slow down. %s", msg)
	case code == "quota_exceeded" || code == "no_capacity" || code == "host_unavailable":
		return cloudkit.Capacity("InstaBox (%s): %s", code, msg)
	case r.Status == http.StatusConflict && code != "idempotency_conflict" && code != "delete_confirmation_required":
		return cloudkit.InvalidState("InstaBox (%s): %s", code, msg)
	}
	return cloudkit.StatusError(vendor, r.Status, strings.TrimSpace(code+" "+msg))
}

// --- mapping ---

// state maps InstaBox's eleven states; error, and one it does not know, is unknown.
func state(s string) wire.CloudInstanceState {
	switch s {
	case "running":
		return wire.CloudInstanceStateRunning
	case "stopped", "suspended":
		return wire.CloudInstanceStateStopped
	case "creating", "starting", "resuming":
		return wire.CloudInstanceStateStarting
	case "stopping", "suspending":
		return wire.CloudInstanceStateStopping
	case "deleting", "deleted":
		return wire.CloudInstanceStateTerminated
	}
	return wire.CloudInstanceStateUnknown
}

func specOf(s machineSpec) *wire.CloudSpec {
	return &wire.CloudSpec{Size: fmt.Sprintf("%d vCPU / %d MiB", s.VCPUs, s.MemMiB), Cpu: float64(s.VCPUs), MemoryMb: s.MemMiB, DiskGb: s.DiskGiB}
}

func (a *adapter) instance(ctx context.Context, acct wire.CloudAccountID, m machine) wire.CloudInstance {
	loc := cloudkit.Locale(ctx)
	in := wire.CloudInstance{Account: acct, ID: wire.CloudInstanceID(m.ID), DisplayName: m.Name, State: state(m.State), Spec: specOf(m.Spec),
		ConsoleURL: dashboard}
	var detail []string
	if m.Free {
		in.Billing = cloudkit.T(loc, "Free sandbox: never billed.", "免费沙箱：不计费。")
	} else {
		in.Billing = cloudkit.T(loc, "Billed to its workspace while it runs.", "运行时由所属工作区付费。")
	}
	detail = append(detail, in.Billing)
	switch {
	case m.State == "suspended":
		detail = append(detail, cloudkit.T(loc, "Paused: its programs resume when it starts.", "已暂停：启动后程序会继续运行。"))
	case in.State == wire.CloudInstanceStateUnknown:
		why := m.State
		if m.LastError != nil && m.LastError.Message != "" {
			why += ": " + m.LastError.Message
		}
		detail = append(detail, cloudkit.T(loc, "InstaBox says: ", "InstaBox 报告的状态：")+why)
	}
	held := false
	if t, err := time.Parse(time.RFC3339, m.Cooldown); err == nil && t.After(time.Now()) {
		held = true
		detail = append(detail, cloudkit.T(loc, "InstaBox holds it until ", "InstaBox 暂时锁定到 ")+t.UTC().Format("2006-01-02 15:04 UTC"))
	}
	in.StateDetail = strings.Join(detail, " ")
	if t, err := time.Parse(time.RFC3339, m.DeleteAt); err == nil {
		in.Lifecycle = &wire.CloudLifecycle{ExpiresAt: t}
	}
	// A sandbox InstaBox made for a CI job is the job's: nothing acts on it.
	if len(m.CIJob) == 0 || string(m.CIJob) == "null" {
		switch in.State {
		case wire.CloudInstanceStateRunning:
			in.Actions = []wire.CloudActionKind{wire.CloudActionKindStop}
		case wire.CloudInstanceStateStopped:
			if !held {
				in.Actions = []wire.CloudActionKind{wire.CloudActionKindStart}
			}
		}
	}
	if in.State != wire.CloudInstanceStateTerminated {
		in.Actions = append(in.Actions, wire.CloudActionKindConsole)
	}
	return in
}

// --- the Adapter ---

// list reads an account's sandboxes. whole is false when it stopped at the page limit with more to read.
func (a *adapter) list(ctx context.Context, key string) (all []machine, whole bool, err error) {
	cursor := ""
	for page := 0; page < maxPages; page++ {
		var out struct {
			Machines   []machine `json:"machines"`
			NextCursor *string   `json:"nextCursor"`
		}
		q := url.Values{"limit": {strconv.Itoa(perPage)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		if err := a.call(ctx, key, http.MethodGet, "/v1/machines", q, nil, nil, &out); err != nil {
			return nil, false, err
		}
		all = append(all, out.Machines...)
		if out.NextCursor == nil || *out.NextCursor == "" {
			return all, true, nil
		}
		cursor = *out.NextCursor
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
		list, _, err := a.list(ctx, acct.Token)
		if err != nil {
			problems, last = append(problems, acct.Account), err
			continue
		}
		for _, m := range list {
			out = append(out, a.instance(ctx, wire.CloudAccountID(acct.Account), m))
		}
	}
	if len(problems) == len(a.accounts) {
		return nil, nil, last
	}
	return out, problems, nil
}

func (a *adapter) get(ctx context.Context, ref wire.CloudInstanceRef) (machine, string, error) {
	var m machine
	key, err := a.key(ref.Account)
	if err != nil {
		return m, "", err
	}
	err = a.call(ctx, key, http.MethodGet, "/v1/machines/"+url.PathEscape(string(ref.ID)), nil, nil, nil, &m)
	return m, key, err
}

func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	m, _, err := a.get(ctx, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	return a.instance(ctx, ref.Account, m), nil
}

func (a *adapter) Action(ctx context.Context, act cloudkit.Action) (wire.CloudActionResult, error) {
	key, err := a.key(act.Ref.Account)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	verb := ""
	switch act.Kind {
	case wire.CloudActionKindStart:
		verb = "start"
	case wire.CloudActionKindStop:
		verb = "stop"
	default:
		return wire.CloudActionResult{}, cloudkit.Unsupported("%s", cloudkit.T(act.Locale, "This action is not supported.", "不支持这个操作。"))
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	// The hub's request id is InstaBox's idempotency key: a retry of the same request is not done twice.
	header := map[string]string{"Idempotency-Key": string(act.RequestID)}
	if err := a.call(ctx, key, http.MethodPost, "/v1/machines/"+url.PathEscape(string(act.Ref.ID))+"/"+verb, nil, header, map[string]any{}, nil); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted}, nil
}

func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, cloudkit.Unsupported("%s", cloudkit.T(cloudkit.Locale(ctx), "Snapshots are managed in InstaBox's dashboard.", "快照请在 InstaBox 控制台里管理。"))
}

// --- offers, create, delete ---

// home is the org new sandboxes are created in, read from InstaBox now with its limits and this month's usage: the
// configured one, else the key's personal org.
func (a *adapter) home(ctx context.Context, key string) (org, error) {
	var list struct {
		Orgs []org `json:"orgs"`
	}
	if err := a.call(ctx, key, http.MethodGet, "/v1/orgs", nil, nil, nil, &list); err != nil {
		return org{}, err
	}
	id := strings.TrimSpace(a.c.Org)
	for _, o := range list.Orgs {
		if (id == "" && o.Personal) || (id != "" && o.ID == id) {
			var full org
			if err := a.call(ctx, key, http.MethodGet, "/v1/orgs/"+url.PathEscape(o.ID), nil, nil, nil, &full); err != nil {
				return org{}, err
			}
			return full, nil
		}
	}
	return org{}, cloudkit.NotFound("InstaBox lists no such workspace for this API key.")
}

func offerID(s machineSpec) wire.CloudOfferID {
	return wire.CloudOfferID(fmt.Sprintf("%dx%d", s.VCPUs, s.MemMiB))
}

// Offers is one offer per account: a sandbox of the first size the workspace's own allowedSpecs lists (its default).
// It is free only in a free-tier workspace, whose sandboxes InstaBox never bills; in a paid one it is paid. When
// InstaBox wants a card on file first, the workspace is disabled or already holds all it may, the offer is blocked.
func (a *adapter) Offers(ctx context.Context) ([]wire.CloudOffer, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	loc := cloudkit.Locale(ctx)
	var out []wire.CloudOffer
	var last error
	for _, acct := range a.accounts {
		o, err := a.home(ctx, acct.Token)
		if err != nil {
			// The account is still shown, with why it could not be read, instead of going missing from the list.
			last = err
			out = append(out, wire.CloudOffer{Account: wire.CloudAccountID(acct.Account), ID: "unread", Cost: wire.CloudCostUnknown,
				Title:   cloudkit.T(loc, "Sandbox (account not read)", "沙箱（账号未能读取）"),
				Blocked: cloudkit.T(loc, "This account could not be read, so nothing is created in it: ", "无法读取这个账号，所以不在里面创建：") + cloudkit.AsError(err).Message})
			continue
		}
		if len(o.AllowedSpecs) == 0 {
			continue
		}
		s := o.AllowedSpecs[0]
		offer := wire.CloudOffer{Account: wire.CloudAccountID(acct.Account), ID: offerID(s), Spec: specOf(s), Cost: wire.CloudCostPaid,
			Title: cloudkit.T(loc, "Sandbox in ", "沙箱，工作区：") + o.Name + " (" + a.c.Template + ")", URL: billingPage,
			Notes: []string{cloudkit.T(loc, "It is kept until you delete it.", "会一直保留，直到你删除它。")}}
		if o.Tier == "free" {
			offer.Cost, offer.IdleStopMinutes = wire.CloudCostFree, freeIdlePauseMinutes
			offer.CostDetail = cloudkit.T(loc, "The free plan's sandbox is never billed.", "免费版的沙箱不计费。")
			if o.Limits != nil && o.Usage != nil && o.Limits.FreeSandboxHours > 0 {
				offer.CostDetail += cloudkit.T(loc, fmt.Sprintf(" %.0f of %.0f free hours used this month.", o.Usage.FreeSandboxHours, o.Limits.FreeSandboxHours),
					fmt.Sprintf(" 本月已用 %.0f / %.0f 免费小时。", o.Usage.FreeSandboxHours, o.Limits.FreeSandboxHours))
			} else {
				offer.CostDetail += cloudkit.T(loc, " InstaBox reports no monthly cap on its hours.", " InstaBox 没有报告每月的小时上限。")
			}
			offer.Notes = append(offer.Notes, cloudkit.T(loc, "The free plan pauses it after 30 idle minutes; that cannot be changed.", "免费版闲置 30 分钟后暂停，无法更改。"))
		} else {
			offer.CostDetail = cloudkit.T(loc, "Every sandbox of a paid workspace is billed to it ("+o.Tier+" plan).", "付费工作区的每台沙箱都会计费（"+o.Tier+" 版）。")
		}
		if len(a.c.AllowDomains) > 0 {
			offer.Notes = append(offer.Notes, cloudkit.T(loc, "It may connect only to: ", "只允许连接：")+strings.Join(a.c.AllowDomains, ", "))
		}
		switch {
		case o.DisabledAt != "":
			offer.Blocked = cloudkit.T(loc, "This workspace's plan ended, so InstaBox creates nothing in it.", "这个工作区的套餐已结束，InstaBox 不会在里面创建任何东西。")
		case o.CardRequired || o.CardMissingAt != "":
			offer.Blocked = cloudkit.T(loc, "InstaBox wants a payment card on file before it creates a free sandbox (it says the card is not charged). Add one yourself in its dashboard; Persona does not.",
				"InstaBox 要求先绑定一张支付卡才能创建免费沙箱（官方说明不会扣费）。请自行在它的控制台绑定，Persona 不会替你操作。")
		case o.Limits != nil && o.Usage != nil && o.Limits.MaxMachines > 0 && o.Usage.Machines >= o.Limits.MaxMachines:
			offer.Blocked = cloudkit.T(loc, fmt.Sprintf("This workspace already holds %d of the %d sandboxes its plan allows.", o.Usage.Machines, o.Limits.MaxMachines),
				fmt.Sprintf("这个工作区已有 %d 台沙箱，套餐上限是 %d 台。", o.Usage.Machines, o.Limits.MaxMachines))
		}
		out = append(out, offer)
	}
	if last != nil && !slices.ContainsFunc(out, func(o wire.CloudOffer) bool { return o.ID != "unread" }) {
		return nil, last // no account could be read at all
	}
	return out, nil
}

func (a *adapter) Managed(ctx context.Context, acct wire.CloudAccountID) ([]cloudkit.ManagedInstance, error) {
	key, err := a.key(acct)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	list, whole, err := a.list(ctx, key)
	if err != nil {
		return nil, err
	}
	if !whole {
		// A marked sandbox may be on a page that was not read: "none" would not be established.
		return nil, cloudkit.Failed("This account has more than %d sandboxes, more than is read here.", perPage*maxPages)
	}
	var out []cloudkit.ManagedInstance
	for _, m := range list {
		if marker := m.Metadata[markerKey]; strings.HasPrefix(marker, cloudkit.MarkerPrefix) && state(m.State) != wire.CloudInstanceStateTerminated {
			out = append(out, cloudkit.ManagedInstance{Marker: marker, Instance: a.instance(ctx, acct, m)})
		}
	}
	return out, nil
}

// Create asks InstaBox for a sandbox of the offer's size, which is one of the workspace's allowedSpecs as read just
// now, with the marker in its metadata, the hub's request id as the idempotency key, and failFast so that no room is
// an error and not a sandbox waiting. The sandbox the answer names is then read back: when it is not the size asked
// for, or is billed where a free one was offered, it is returned with the error and the Provider removes it.
func (a *adapter) Create(ctx context.Context, r cloudkit.CreateRequest) (wire.CloudInstance, error) {
	key, err := a.key(r.Account)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	o, err := a.home(ctx, key)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	var size *machineSpec
	for i := range o.AllowedSpecs {
		if offerID(o.AllowedSpecs[i]) == r.Offer.ID {
			size = &o.AllowedSpecs[i]
		}
	}
	if size == nil {
		return wire.CloudInstance{}, cloudkit.Refused("InstaBox no longer lists that size for this workspace.")
	}
	meta := map[string]string{markerKey: r.Marker}
	if r.Name != "" {
		meta["persona_name"] = r.Name
	}
	body := map[string]any{"orgId": o.ID, "templateId": a.c.Template, "name": r.Marker, "vcpus": size.VCPUs, "memMiB": size.MemMiB,
		"metadata": meta, "failFast": true}
	if len(a.c.AllowDomains) > 0 {
		body["networkPolicy"] = map[string]any{"outbound": "restricted", "allowDomains": a.c.AllowDomains}
	}
	var op operation
	if err := a.call(ctx, key, http.MethodPost, "/v1/machines", nil, map[string]string{"Idempotency-Key": string(r.RequestID)}, body, &op); err != nil {
		return wire.CloudInstance{}, err
	}
	if op.MachineID == "" {
		return wire.CloudInstance{}, cloudkit.Failed("InstaBox did not say which sandbox it created.")
	}
	made := wire.CloudInstance{Account: r.Account, ID: wire.CloudInstanceID(op.MachineID), DisplayName: r.Marker, State: wire.CloudInstanceStateStarting}
	m, _, err := a.get(ctx, wire.CloudInstanceRef{Account: r.Account, ID: made.ID})
	if err != nil {
		return made, err
	}
	made = a.instance(ctx, r.Account, m)
	switch {
	case m.Spec.VCPUs != size.VCPUs || m.Spec.MemMiB != size.MemMiB:
		return made, cloudkit.Failed("InstaBox created a sandbox of another size than was asked for (%d vCPU / %d MiB).", m.Spec.VCPUs, m.Spec.MemMiB)
	case r.Offer.Cost == wire.CloudCostFree && !m.Free:
		return made, cloudkit.Failed("InstaBox created a sandbox that is billed, where a free one was offered.")
	}
	return made, nil
}

// Deletion cannot read what is inside a sandbox: unsaved work is unknown.
func (a *adapter) Deletion(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudDeletion, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	if _, _, err := a.get(ctx, ref); err != nil {
		return wire.CloudDeletion{}, err
	}
	loc := cloudkit.Locale(ctx)
	return wire.CloudDeletion{Unsaved: wire.CloudUnsavedUnknown,
		Detail:   cloudkit.T(loc, "InstaBox does not say what is inside a sandbox.", "InstaBox 不报告沙箱里有什么。"),
		Warnings: []string{cloudkit.T(loc, "Its system files and its storage (/data) are deleted. Snapshots saved from it are kept.", "它的系统文件和存储（/data）都会被删除；从它保存的快照会保留。")}}, nil
}

// Delete sends InstaBox's delete with its confirmation header, the sandbox's own id: InstaBox refuses any other value,
// so a wrong id cannot remove another sandbox.
func (a *adapter) Delete(ctx context.Context, ref wire.CloudInstanceRef, id wire.CloudRequestID) (wire.CloudActionResult, error) {
	key, err := a.key(ref.Account)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	header := map[string]string{"Idempotency-Key": "delete-" + string(id), "X-Confirm-Delete": string(ref.ID)}
	if err := a.call(ctx, key, http.MethodDelete, "/v1/machines/"+url.PathEscape(string(ref.ID)), nil, header, nil, nil); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted}, nil
}
