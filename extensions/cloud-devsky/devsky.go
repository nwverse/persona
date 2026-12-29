package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The adapter for Devsky (Agent API, https://devsky.cloud/agent-openapi.json, version 1.4.0, and
// https://devsky.cloud/legal/terms). An account is one API key ("default", or "name=key" lines); an instance id is the
// machine's name.
//
// Two of Devsky's own rules shape it. A stopped machine takes its disk with it and Devsky keeps no backup (terms, 6),
// so there is no stop and no action of the provider's own: the one write is the hub's delete, which the owner answers
// in person and which says that the disk is lost. And the free machine "cannot start from a
// VPN, proxy or datacenter" (terms, 3) without Devsky saying whose address that is, so nothing is started from here:
// the offer is blocked and points to Devsky's site. The Agent API description has no call that starts a saved machine
// again by its name, and none for its snapshots, so neither is offered.

const (
	defaultBaseURL = "https://devsky.cloud"
	vendor         = "Devsky"
	accountPage    = "https://devsky.cloud/account"
	listBudget     = 18 * time.Second
	readBudget     = 14 * time.Second
	writeBudget    = 28 * time.Second
)

type config struct {
	Keys    string
	BaseURL string // tests only
	HTTP    *http.Client
}

type adapter struct {
	// shown is each machine as Deletion last read it: what a delete that follows is held to.
	mu    sync.Mutex
	shown map[wire.CloudInstanceRef]string

	base     string
	client   *http.Client
	accounts []cloudkit.NamedToken
	byName   map[string]string
}

func newAdapter(c config) (cloudkit.Adapter, error) {
	a := &adapter{base: strings.TrimSpace(c.BaseURL), client: c.HTTP, byName: map[string]string{}, shown: map[wire.CloudInstanceRef]string{}}
	if a.base == "" {
		a.base = defaultBaseURL
	}
	if _, err := cloudkit.JoinURL(a.base, "/api/agent/sandboxes", nil); err != nil {
		return nil, err
	}
	a.accounts = cloudkit.ParseNamedTokens(c.Keys)
	if len(a.accounts) == 0 {
		return nil, cloudkit.NotSignedIn("No Devsky API key is set up.")
	}
	if one, two, same := cloudkit.SameCredential(a.accounts); same {
		return nil, cloudkit.NotSignedIn("The accounts %s and %s hold the same Devsky API key. Give each account its own key, once.", one, two)
	}
	for _, t := range a.accounts {
		if strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, cloudkit.NotSignedIn("The Devsky API key of account %s is not usable.", t.Account)
		}
		a.byName[t.Account] = t.Token
	}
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

// sandbox is Devsky's Sandbox. Its ip is not read: Devsky's machines have a private address and no inbound ports.
type sandbox struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Size   string `json:"size"`
	OS     string `json:"os"`
	Free   bool   `json:"free"`
	VCPUs  *int   `json:"vcpus"`
	RAMMb  *int64 `json:"ram_mb"`
	DiskGb *int64 `json:"disk_gb"`
}

func (a *adapter) key(acct wire.CloudAccountID) (string, error) {
	k, ok := a.byName[string(acct)]
	if !ok {
		return "", cloudkit.NotFound("No such Devsky account is set up.")
	}
	return k, nil
}

func (a *adapter) call(ctx context.Context, key, method, path string, out any) error {
	u, err := cloudkit.JoinURL(a.base, "/api/agent"+path, nil)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return cloudkit.Failed("the request could not be made")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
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

// statusError classifies Devsky's errors: a key without the scope is not_signed_in, naming the scope; a 402 is
// refused in Devsky's words; a full pool is capacity; 429 is rate_limited.
func statusError(r *cloudkit.Response) error {
	var body struct {
		Error    string   `json:"error"`
		Code     string   `json:"code"`
		Required []string `json:"required_scopes"`
	}
	_ = json.Unmarshal(r.Body, &body)
	switch {
	case r.Status == http.StatusUnauthorized:
		return cloudkit.NotSignedIn("Devsky refused the API key (%s). Its keys last 30 days by default: create a new one.", body.Code)
	case r.Status == http.StatusForbidden:
		return cloudkit.NotSignedIn("Devsky: the API key may not do this (%s; it needs %s). %s", body.Code, strings.Join(body.Required, ", "), body.Error)
	case r.Status == http.StatusPaymentRequired:
		return cloudkit.Refused("Devsky wants credit for this (%s): %s Nothing was changed.", body.Code, body.Error)
	case r.Status == http.StatusTooManyRequests:
		return cloudkit.RateLimited("Devsky asks to slow down. %s", body.Error)
	case r.Status == http.StatusServiceUnavailable:
		return cloudkit.Capacity("Devsky (%s): %s", body.Code, body.Error)
	}
	return cloudkit.StatusError(vendor, r.Status, strings.TrimSpace(body.Code+" "+body.Error))
}

// state maps Devsky's three statuses (the third is the French word its description lists); another is unknown. A
// saved or stopped machine is stopped, with no start: the description has no call that starts it again.
func state(s string) wire.CloudInstanceState {
	switch s {
	case "running":
		return wire.CloudInstanceStateRunning
	case "saved", "arrêtée":
		return wire.CloudInstanceStateStopped
	}
	return wire.CloudInstanceStateUnknown
}

func (a *adapter) instance(ctx context.Context, acct wire.CloudAccountID, s sandbox) wire.CloudInstance {
	loc := cloudkit.Locale(ctx)
	in := wire.CloudInstance{Account: acct, ID: wire.CloudInstanceID(s.Name), DisplayName: s.Name, State: state(s.Status), ConsoleURL: accountPage,
		Spec: &wire.CloudSpec{Size: s.Size, OS: s.OS}}
	if s.VCPUs != nil {
		in.Spec.Cpu = float64(*s.VCPUs)
	}
	if s.RAMMb != nil {
		in.Spec.MemoryMb = *s.RAMMb
	}
	if s.DiskGb != nil {
		in.Spec.DiskGb = *s.DiskGb
	}
	var detail []string
	if s.Free {
		in.Billing = cloudkit.T(loc, "Devsky's free machine: not charged.", "Devsky 的免费机器：不收费。")
	} else {
		in.Billing = cloudkit.T(loc, "Charged by the half hour from your Devsky credit.", "按半小时从你的 Devsky 额度扣费。")
	}
	detail = append(detail, in.Billing)
	switch {
	case in.State == wire.CloudInstanceStateUnknown:
		detail = append(detail, cloudkit.T(loc, "Devsky says: ", "Devsky 报告的状态：")+s.Status)
	case in.State == wire.CloudInstanceStateRunning && s.Free:
		detail = append(detail, idleFree(loc))
	case in.State == wire.CloudInstanceStateRunning:
		detail = append(detail, idlePaid(loc))
	}
	in.StateDetail = strings.Join(detail, " ")
	in.Actions = []wire.CloudActionKind{wire.CloudActionKindConsole}
	return in
}

func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	var out []wire.CloudInstance
	var problems []string
	var last error
	for _, acct := range a.accounts {
		var list struct {
			Sandboxes []sandbox `json:"sandboxes"`
		}
		if err := a.call(ctx, acct.Token, http.MethodGet, "/sandboxes", &list); err != nil {
			problems, last = append(problems, acct.Account), err
			continue
		}
		for _, s := range list.Sandboxes {
			if s.Name != "" {
				out = append(out, a.instance(ctx, wire.CloudAccountID(acct.Account), s))
			}
		}
	}
	if len(problems) == len(a.accounts) {
		return nil, nil, last
	}
	return out, problems, nil
}

func (a *adapter) get(ctx context.Context, ref wire.CloudInstanceRef) (sandbox, string, error) {
	key, err := a.key(ref.Account)
	if err != nil {
		return sandbox{}, "", err
	}
	var one struct {
		Sandbox sandbox `json:"sandbox"`
	}
	if err := a.call(ctx, key, http.MethodGet, "/sandboxes/"+url.PathEscape(string(ref.ID)), &one); err != nil {
		return sandbox{}, "", err
	}
	if one.Sandbox.Name != string(ref.ID) {
		return sandbox{}, "", cloudkit.NotFound("Devsky lists no such machine.")
	}
	return one.Sandbox, key, nil
}

func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	s, _, err := a.get(ctx, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	return a.instance(ctx, ref.Account, s), nil
}

// idleFree and idlePaid are Devsky's own rules for removing an idle machine (terms and pricing, read 2026-12-27).
func idleFree(loc string) string {
	return cloudkit.T(loc, "Devsky removes a free machine that stays idle for 30 minutes (median CPU under 0.2%), with its disk and without a backup, unless the account has an active subscription or Priority pass.",
		"免费机器闲置 30 分钟（CPU 中位数低于 0.2%）就会被 Devsky 删除，磁盘一并删除且不备份；账号有有效订阅或 Priority pass 的除外。")
}

func idlePaid(loc string) string {
	return cloudkit.T(loc, "Devsky may remove a running paid machine without a snapshot when its average CPU over 24 hours is under 0.2%.",
		"运行中的付费机器如果 24 小时平均 CPU 低于 0.2%，可能被 Devsky 不留快照地删除。")
}

// fingerprint is what tells one machine from another that answers to the same name: its status, size and free flag.
func fingerprint(s sandbox) string {
	n := func(p *int64) int64 {
		if p == nil {
			return -1
		}
		return *p
	}
	cpus := int64(-1)
	if s.VCPUs != nil {
		cpus = int64(*s.VCPUs)
	}
	return fmt.Sprint(s.Name, "|", s.Status, "|", s.Size, "|", s.OS, "|", s.Free, "|", cpus, "|", n(s.RAMMb), "|", n(s.DiskGb))
}

// release stops the machine at Devsky, which deletes its disk with it. The machine is read again first. Its name is
// all Devsky gives to tell machines apart, and Devsky does not say whether a name is used again: when what answers to
// the name now is not what Deletion last read under it (another size, status or free flag), nothing is released.
func (a *adapter) release(ctx context.Context, ref wire.CloudInstanceRef) error {
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	now, key, err := a.get(ctx, ref)
	if err != nil {
		return err
	}
	a.mu.Lock()
	shown, was := a.shown[ref]
	a.mu.Unlock()
	if was && shown != fingerprint(now) {
		return cloudkit.InvalidState("The Devsky machine %s is not the one that was shown any more (its size or status changed). It was not deleted: look at it again.", now.Name)
	}
	return a.call(ctx, key, http.MethodPost, "/sandboxes/"+url.PathEscape(string(ref.ID))+"/stop", nil)
}

// Action answers no write: Devsky's only one loses the disk, and that is asked for as a delete.
func (a *adapter) Action(_ context.Context, act cloudkit.Action) (wire.CloudActionResult, error) {
	return wire.CloudActionResult{}, cloudkit.Unsupported("%s", cloudkit.T(act.Locale, "This action is not supported.", "不支持这个操作。"))
}

func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, cloudkit.Unsupported("%s", cloudkit.T(cloudkit.Locale(ctx), "Devsky's Agent API has no call for snapshots.", "Devsky 的 Agent 接口没有快照相关的调用。"))
}

// Offers is one offer per account, always blocked: Persona starts no Devsky machine. Its cost is unknown, since the
// first small machine of an account is free and a second is charged, and Devsky decides which when it starts.
func (a *adapter) Offers(ctx context.Context) ([]wire.CloudOffer, error) {
	loc := cloudkit.Locale(ctx)
	var out []wire.CloudOffer
	for _, acct := range a.accounts {
		out = append(out, wire.CloudOffer{Account: wire.CloudAccountID(acct.Account), ID: "small", Cost: wire.CloudCostUnknown, URL: accountPage,
			Title:      cloudkit.T(loc, "Devsky small machine", "Devsky 小型机器"),
			Spec:       &wire.CloudSpec{Size: "small", Cpu: 4, MemoryMb: 8192, DiskGb: 30},
			CostDetail: cloudkit.T(loc, "Unknown: an account's first small machine is free and a second is charged, and Devsky decides which when it starts.", "未知：每个账号的第一台小型机器免费，第二台收费，由 Devsky 在启动时决定。"),
			Blocked:    cloudkit.T(loc, "Devsky does not let its free machine start from a VPN, proxy or datacenter, and does not say whose network that is. So Persona starts none: start it yourself on Devsky's site, and it then shows here.", "Devsky 不允许免费机器从 VPN、代理或机房网络启动，也没有说明检查的是谁的网络。所以 Persona 不代为启动：请自己在 Devsky 官网启动，之后会显示在这里。"),
			Notes: []string{
				cloudkit.T(loc, "A stopped, deleted or suspended machine loses its disk; Devsky keeps no backup.", "机器停止、删除或被暂停时磁盘一并丢失；Devsky 不做备份。"),
				idleFree(loc), idlePaid(loc),
			}})
	}
	return out, nil
}

// Deletion cannot read what is on a machine: unsaved work is unknown, and the disk goes with the machine.
func (a *adapter) Deletion(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudDeletion, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	read, _, err := a.get(ctx, ref)
	if err != nil {
		return wire.CloudDeletion{}, err
	}
	a.mu.Lock()
	a.shown[ref] = fingerprint(read)
	a.mu.Unlock()
	loc := cloudkit.Locale(ctx)
	return wire.CloudDeletion{Unsaved: wire.CloudUnsavedUnknown,
		Detail: cloudkit.T(loc, "Devsky does not say what is on a machine.", "Devsky 不报告机器上有什么。"),
		Warnings: []string{
			cloudkit.T(loc, "Its disk is deleted with it and Devsky keeps no backup.", "磁盘会随机器一起删除，Devsky 不做备份。"),
			cloudkit.T(loc, "Devsky names machines itself and does not say whether a name is used again: check the size and state above against the machine you mean.", "机器名由 Devsky 分配，官方没有说明名字是否会复用：请对照上面的规格和状态确认是你要删的那台。"),
		}}, nil
}

// Delete is the same release: at Devsky a machine that is stopped is gone.
func (a *adapter) Delete(ctx context.Context, ref wire.CloudInstanceRef, _ wire.CloudRequestID) (wire.CloudActionResult, error) {
	if err := a.release(ctx, ref); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusDone}, nil
}
