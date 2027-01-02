// Package liveterminal is the cloud-hosts adapter for LiveTerminal (https://liveterminal.ai): its VPSs as instances,
// read, started and stopped through the MCP server it documents (https://docs.liveterminal.ai/mcp/). LiveTerminal
// publishes no reference for a REST API that lists VPSs, so none is guessed here.
//
// The documentation names the tools, not the fields of their answers. The adapter therefore takes each tool's own
// input schema from tools/list, accepts the usual spellings of a field, and leaves out what it does not find. It has
// been tested against a fake server only, never against a real account.
//
// An account is one API token. The tools a token sees follow its scopes, so a token of the read role offers no start
// or stop here. Nothing is created, resized, hibernated, restored or deleted.
package liveterminal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona/sdk/go/wire"
)

// DefaultBaseURL is where the MCP server lives; ConsoleURL is the dashboard, which has no documented page address
// per VPS.
const (
	DefaultBaseURL = "https://app.liveterminal.ai"
	ConsoleURL     = "https://app.liveterminal.ai/"
)

const (
	vendor          = "LiveTerminal"
	protocolVersion = "2025-06-18"
	listBudget      = 18 * time.Second
	callBudget      = 14 * time.Second
	writeBudget     = 28 * time.Second
	parallel        = 8 // accounts read at once
)

// Config is the adapter's setup.
type Config struct {
	Tokens  string       // one API token, or "name=token" lines (core.ParseNamedTokens)
	BaseURL string       // for tests only (DefaultBaseURL when empty)
	HTTP    *http.Client // core.NewHTTPClient when nil
}

type adapter struct {
	base     string
	client   *http.Client
	accounts []core.NamedToken
}

// New is the adapter for the accounts of c.Tokens: not_signed_in when there is no usable token.
func New(c Config) (core.Adapter, error) {
	a := &adapter{base: strings.TrimSpace(c.BaseURL), client: c.HTTP, accounts: core.ParseNamedTokens(c.Tokens)}
	if a.base == "" {
		a.base = DefaultBaseURL
	}
	if _, err := core.JoinURL(a.base, "/mcp", nil); err != nil {
		return nil, err
	}
	if len(a.accounts) == 0 {
		return nil, core.NotSignedIn("No LiveTerminal API token is set up.")
	}
	for _, t := range a.accounts {
		if strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, core.NotSignedIn("The LiveTerminal API token of account %s is not usable.", t.Account)
		}
	}
	if a.client == nil {
		a.client = core.NewHTTPClient(core.HTTPOptions{})
	}
	return a, nil
}

// SecretValues are the tokens.
func (a *adapter) SecretValues() []string {
	out := make([]string, 0, len(a.accounts))
	for _, t := range a.accounts {
		out = append(out, t.Token)
	}
	return out
}

// --- MCP over Streamable HTTP ---

// session is one short conversation with the MCP server: initialize, then calls.
type session struct {
	a     *adapter
	token string
	id    string // Mcp-Session-Id, when the server gives one
	next  int
	tools map[string]tool
}

type tool struct {
	Name        string `json:"name"`
	InputSchema struct {
		Properties map[string]struct {
			Type any `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	} `json:"inputSchema"`
}

type rpcAnswer struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *session) post(ctx context.Context, msg map[string]any) (*core.Response, error) {
	u, err := core.JoinURL(s.a.base, "/mcp", nil)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, core.Failed("the request could not be made")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(b))
	if err != nil {
		return nil, core.Failed("the request could not be made")
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", protocolVersion)
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
	}
	return core.Do(ctx, s.a.client, req)
}

// rpc asks one method and decodes its result.
func (s *session) rpc(ctx context.Context, method string, params any, out any) error {
	s.next++
	resp, err := s.post(ctx, map[string]any{"jsonrpc": "2.0", "id": s.next, "method": method, "params": params})
	if err != nil {
		return err
	}
	if !resp.OK() {
		var p struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(resp.Body, &p)
		return s.fail(p.Code, resp.Status, p.Detail)
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		s.id = id
	}
	ans, ok := answerOf(resp.Body, s.next)
	if !ok {
		return core.Failed("%s's answer could not be read", vendor)
	}
	if ans.Error != nil {
		return core.Failed("%s: %s", vendor, s.scrub(ans.Error.Message))
	}
	if out != nil && json.Unmarshal(ans.Result, out) != nil {
		return core.Failed("%s's answer could not be read", vendor)
	}
	return nil
}

// answerOf finds the answer to id in a JSON body or in the data lines of an event stream.
func answerOf(body []byte, id int) (rpcAnswer, bool) {
	want, _ := json.Marshal(id)
	match := func(b []byte) (rpcAnswer, bool) {
		var r rpcAnswer
		return r, json.Unmarshal(b, &r) == nil && bytes.Equal(bytes.TrimSpace(r.ID), want)
	}
	if r, ok := match(body); ok {
		return r, true
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(nil, len(body)+1)
	var data []byte
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
			data = append(append(data, strings.TrimPrefix(d, " ")...), '\n')
			continue
		}
		if sc.Text() == "" {
			if r, ok := match(data); ok {
				return r, true
			}
			data = nil
		}
	}
	return match(data)
}

// open starts a session and reads which tools the token may use.
func (a *adapter) open(ctx context.Context, token string) (*session, error) {
	s := &session{a: a, token: token, tools: map[string]tool{}}
	if err := s.rpc(ctx, "initialize", map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "persona-cloud-hosts", "version": "1"}}, nil); err != nil {
		return nil, err
	}
	if _, err := s.post(ctx, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		return nil, err
	}
	cursor := ""
	for page := 0; page < 10; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var out struct {
			Tools      []tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := s.rpc(ctx, "tools/list", params, &out); err != nil {
			return nil, err
		}
		for _, t := range out.Tools {
			s.tools[t.Name] = t
		}
		if cursor = out.NextCursor; cursor == "" {
			break
		}
	}
	if _, ok := s.tools["vps_list"]; !ok {
		return nil, core.NotSignedIn("The LiveTerminal API token may not list VPSs: make one with the read role.")
	}
	return s, nil
}

// call runs a tool and answers its data: structuredContent, else the JSON of its text.
func (s *session) call(ctx context.Context, name string, args map[string]any) (any, error) {
	var out struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := s.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &out); err != nil {
		return nil, err
	}
	var v any
	text := ""
	if len(out.StructuredContent) > 0 && string(out.StructuredContent) != "null" {
		_ = json.Unmarshal(out.StructuredContent, &v)
	}
	for _, c := range out.Content {
		if c.Type != "text" {
			continue
		}
		if text == "" {
			text = c.Text
		}
		if v == nil {
			_ = json.Unmarshal([]byte(c.Text), &v)
		}
	}
	if out.IsError {
		m, _ := v.(map[string]any)
		if e, ok := m["error"].(map[string]any); ok {
			m = e
		}
		if d := str(m, "detail", "message", "title"); d != "" {
			text = d
		}
		return nil, s.fail(str(m, "code"), 0, text)
	}
	if v == nil {
		return nil, core.Failed("%s's answer to %s could not be read", vendor, name)
	}
	return v, nil
}

func (s *session) scrub(t string) string {
	return core.OneLine(strings.ReplaceAll(t, s.token, "[redacted]"), 0)
}

// fail is LiveTerminal's error code (the MCP page's list, and the codes of its HTTP answers) in the hub's vocabulary.
func (s *session) fail(code string, status int, detail string) *core.Error {
	text := vendor + ": " + s.scrub(detail)
	if strings.TrimSpace(detail) == "" {
		text = vendor + " answered " + strings.ReplaceAll(code, "_", " ")
	}
	switch code {
	case "unauthenticated", "forbidden", "service_not_allowed":
		return core.NotSignedIn("%s", text)
	case "not_found", "vps_not_found":
		return core.NotFound("%s", text)
	case "vps_busy", "vps_not_running", "vps_not_answering":
		return core.InvalidState("%s", text)
	case "unknown_outcome": // it may have happened: never retried by itself
		return core.Failed("%s", text)
	}
	if status != 0 {
		return core.StatusError(vendor, status, s.scrub(detail))
	}
	return core.Failed("%s", text)
}

// vpsArgs names the VPS the way the tool's own schema does, and passes the idempotency key where the tool takes one.
func (s *session) vpsArgs(name, id, requestID string) (map[string]any, error) {
	t, ok := s.tools[name]
	if !ok {
		return nil, core.Unsupported("This LiveTerminal API token may not do that (%s).", name)
	}
	key := ""
	for _, k := range []string{"vpsId", "vps_id", "id", "vps"} {
		if _, ok := t.InputSchema.Properties[k]; ok {
			key = k
			break
		}
	}
	if key == "" && len(t.InputSchema.Required) == 1 {
		key = t.InputSchema.Required[0]
	}
	if key == "" {
		return nil, core.Unsupported("LiveTerminal's %s tool no longer says which field names the VPS.", name)
	}
	args := map[string]any{key: id}
	if _, ok := t.InputSchema.Properties["idempotencyKey"]; ok && requestID != "" {
		args["idempotencyKey"] = requestID
	}
	return args, nil
}

// --- the answers' fields ---

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func num(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if f, ok := m[k].(float64); ok && f > 0 {
			return f
		}
	}
	return 0
}

// object is v itself, or what it wraps under one of keys.
func object(v any, keys ...string) map[string]any {
	m, _ := v.(map[string]any)
	for _, k := range keys {
		if in, ok := m[k].(map[string]any); ok {
			return in
		}
	}
	return m
}

// items is the list v is, or the one it wraps; ok is false when there is no list at all, so a changed answer is an
// error rather than "no VPSs".
func items(v any, keys ...string) (out []map[string]any, ok bool) {
	l, ok := v.([]any)
	if m, is := v.(map[string]any); is {
		for _, k := range keys {
			if l, ok = m[k].([]any); ok {
				break
			}
		}
	}
	for _, e := range l {
		if m, is := e.(map[string]any); is {
			out = append(out, m)
		}
	}
	return out, ok
}

func vpsID(m map[string]any) string { return str(m, "id", "vpsId", "vps_id") }

// stateOf is LiveTerminal's word for a VPS's state. A word not known here is unknown, with the word as the detail.
func stateOf(word, loc string) (wire.CloudInstanceState, string) {
	switch strings.ToLower(word) {
	case "running":
		return wire.CloudInstanceStateRunning, ""
	case "stopped":
		return wire.CloudInstanceStateStopped, ""
	case "sleeping", "hibernated":
		return wire.CloudInstanceStateStopped, core.T(loc, "Sleeping: its memory is saved, and starting wakes it where it left off.", "正在休眠：内存已保存，启动后从原处继续。")
	case "creating", "starting", "waking":
		return wire.CloudInstanceStateStarting, ""
	case "stopping", "hibernating":
		return wire.CloudInstanceStateStopping, ""
	case "restarting":
		return wire.CloudInstanceStateRebooting, ""
	case "deleted", "deleting":
		return wire.CloudInstanceStateTerminated, ""
	}
	return wire.CloudInstanceStateUnknown, core.OneLine(word, 120)
}

func (s *session) instance(account string, m map[string]any, loc string) wire.CloudInstance {
	in := wire.CloudInstance{Account: wire.CloudAccountID(account), ID: wire.CloudInstanceID(vpsID(m)),
		DisplayName: str(m, "name", "displayName"), Region: str(m, "region", "location"), ConsoleURL: ConsoleURL,
		Actions: []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}}
	in.State, in.StateDetail = stateOf(str(m, "state", "status"), loc)
	size := m
	for _, k := range []string{"configuration", "size", "resources"} {
		if o, ok := m[k].(map[string]any); ok {
			size = o
			break
		}
	}
	spec := wire.CloudSpec{Cpu: num(size, "vcpus", "vCpus", "cpus"), DiskGb: int64(num(size, "rootDiskGib", "diskGib", "root_disk_gib")),
		MemoryMb: int64(num(size, "memoryGib", "memory_gib") * 1024), OS: str(m, "os", "image"), Arch: str(m, "arch", "architecture")}
	if spec.MemoryMb == 0 {
		spec.MemoryMb = int64(num(size, "memoryMib", "memory_mib"))
	}
	if spec != (wire.CloudSpec{}) {
		in.Spec = &spec
	}
	for _, k := range []string{"ipv4", "publicIpv4", "dedicatedIpv4", "ipv6", "publicIpv6"} {
		if ip, err := netip.ParseAddr(str(m, k)); err == nil {
			if ip.IsPrivate() {
				in.PrivateIps = append(in.PrivateIps, ip.String())
			} else {
				in.PublicIps = append(in.PublicIps, ip.String())
			}
		}
	}
	offer := func(tool string, kind wire.CloudActionKind) {
		if _, ok := s.tools[tool]; ok {
			in.Actions = append(in.Actions, kind)
		}
	}
	switch in.State {
	case wire.CloudInstanceStateStopped:
		offer("vps_start", wire.CloudActionKindStart)
	case wire.CloudInstanceStateRunning:
		offer("vps_stop", wire.CloudActionKindStop)
	}
	if in.State != wire.CloudInstanceStateTerminated {
		offer("snapshot_list", wire.CloudActionKindSnapshotList)
	}
	return in
}

// --- the contract ---

func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	lists, errs := make([][]wire.CloudInstance, len(a.accounts)), make([]error, len(a.accounts))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, acct := range a.accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			lists[i], errs[i] = a.list(ctx, acct)
		}()
	}
	wg.Wait()
	var out []wire.CloudInstance
	var problems []string
	for i, acct := range a.accounts {
		if errs[i] != nil {
			problems = append(problems, acct.Account)
			continue
		}
		out = append(out, lists[i]...)
	}
	if len(problems) == len(a.accounts) {
		return nil, nil, errs[0]
	}
	return out[:min(len(out), core.MaxInstances)], problems, nil
}

func (a *adapter) list(ctx context.Context, acct core.NamedToken) ([]wire.CloudInstance, error) {
	s, err := a.open(ctx, acct.Token)
	if err != nil {
		return nil, err
	}
	v, err := s.call(ctx, "vps_list", nil)
	if err != nil {
		return nil, err
	}
	l, ok := items(v, "vpss", "vpses", "vps", "items", "data")
	if !ok {
		return nil, core.Failed("LiveTerminal's list of VPSs could not be read")
	}
	var out []wire.CloudInstance
	for _, m := range l {
		if vpsID(m) != "" {
			out = append(out, s.instance(acct.Account, m, core.Locale(ctx)))
		}
	}
	return out, nil
}

// at opens the account ref names.
func (a *adapter) at(ctx context.Context, ref wire.CloudInstanceRef) (*session, error) {
	for _, t := range a.accounts {
		if t.Account == string(ref.Account) {
			return a.open(ctx, t.Token)
		}
	}
	return nil, core.NotFound("%s", core.T(core.Locale(ctx), "LiveTerminal has no such VPS.", "LiveTerminal 没有这台机器。"))
}

func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, callBudget)
	defer cancel()
	s, err := a.at(ctx, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	args, err := s.vpsArgs("vps_get", string(ref.ID), "")
	if err != nil {
		return wire.CloudInstance{}, err
	}
	v, err := s.call(ctx, "vps_get", args)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	m := object(v, "vps", "data")
	if vpsID(m) != string(ref.ID) {
		return wire.CloudInstance{}, core.Failed("LiveTerminal answered for another VPS")
	}
	return s.instance(string(ref.Account), m, core.Locale(ctx)), nil
}

// Action starts or stops a VPS. LiveTerminal answers a change with an Operation, so the request is accepted, not done.
func (a *adapter) Action(ctx context.Context, act core.Action) (wire.CloudActionResult, error) {
	name := map[wire.CloudActionKind]string{wire.CloudActionKindStart: "vps_start", wire.CloudActionKindStop: "vps_stop"}[act.Kind]
	if name == "" {
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale, "LiveTerminal does not offer this action here.", "这里不支持对 LiveTerminal 执行这个操作。"))
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	s, err := a.at(ctx, act.Ref)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	args, err := s.vpsArgs(name, string(act.Ref.ID), string(act.RequestID))
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	if _, err := s.call(ctx, name, args); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted}, nil
}

func (a *adapter) Snapshots(ctx context.Context, ref wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, callBudget)
	defer cancel()
	s, err := a.at(ctx, ref)
	if err != nil {
		return nil, err
	}
	args, err := s.vpsArgs("snapshot_list", string(ref.ID), "")
	if err != nil {
		return nil, err
	}
	v, err := s.call(ctx, "snapshot_list", args)
	if err != nil {
		return nil, err
	}
	l, ok := items(v, "snapshots", "items", "data")
	if !ok {
		return nil, core.Failed("LiveTerminal's list of snapshots could not be read")
	}
	var out []wire.CloudSnapshot
	for _, m := range l {
		id := str(m, "id", "snapshotId")
		if id == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339, str(m, "createdAt", "created_at"))
		state := wire.CloudSnapshotStateReady
		switch strings.ToLower(str(m, "state", "status")) {
		case "creating", "pending":
			state = wire.CloudSnapshotStateCreating
		case "failed":
			state = wire.CloudSnapshotStateFailed
		case "deleting":
			state = wire.CloudSnapshotStateDeleting
		}
		out = append(out, wire.CloudSnapshot{ID: wire.CloudSnapshotID(id), Name: str(m, "name"), State: state, CreatedAt: at})
	}
	return out, nil
}
