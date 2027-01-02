package ccplugin

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Handler routes a plugin request after the socket peer has been identified.
type Handler func(context.Context, Request) (int, any)

func (h Handler) ServeHTTP(ctx context.Context, c net.Conn, first []byte, rest *bufio.Reader) {
	bodyLimit, reqLimit := peer.RequestLimits(first)
	br := peer.NewHTTPRequestReader(first, rest, reqLimit)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, bodyLimit+1))
	if err != nil || int64(len(body)) > bodyLimit {
		writeCCPluginHTTP(c, http.StatusRequestEntityTooLarge, map[string]string{"error": "too_large"})
		return
	}
	// The plugin going away (its session ended, a reload) ends a poll it left waiting.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = br.ReadByte()
		cancel()
	}()
	status, out := h.request(ctx, c, req.Method, req.URL.Path, body)
	writeCCPluginHTTP(c, status, out)
}

type envelope struct {
	SessionID         string            `json:"session_id"`
	PluginVersion     string            `json:"plugin_version"`
	EngineVersion     string            `json:"engine_version"`
	Capabilities      []string          `json:"capabilities"`
	ClassicPassedOver bool              `json:"classic_passed_over"`
	ObservedEffort    peer.PluginEffort `json:"observed_effort"`
	WaitMS            int64             `json:"wait_ms"`
	ID                string            `json:"id"`
	Submitted         bool              `json:"submitted"`
	Reason            string            `json:"reason"`
	Phase             string            `json:"phase"`
	Trigger           string            `json:"trigger"`
}

// Request has a kernel-verified peer. Check its session before routing.
type Request struct {
	in    envelope
	body  []byte
	route string
	pid   int
}
type refusal struct {
	Error string `json:"error"`
	Retry int64  `json:"retry_ms"`
}

func (r Request) PID() int                        { return r.pid }
func (r Request) Session() string                 { return r.in.SessionID }
func (r Request) Route() string                   { return r.route }
func (r Request) Matches(id string, ok bool) bool { return ok && r.in.SessionID == id }

func (h Handler) request(ctx context.Context, c net.Conn, method, path string, body []byte) (int, any) {
	what, ok := peer.PluginRoute(method, path)
	if !ok {
		return http.StatusNotFound, map[string]string{"error": "unknown"}
	}
	var in envelope
	if json.Unmarshal(body, &in) != nil || !nodeclient.ValidSessionID(in.SessionID) {
		return http.StatusBadRequest, map[string]string{"error": "invalid"}
	}
	pid, err := peer.SocketPeerPID(c)
	if err != nil || pid <= 0 {
		// A system that does not say who is at the other end: nothing is handed to anyone.
		return http.StatusForbidden, refusal{"peer_unknown", peer.PluginOtherRetry.Milliseconds()}
	}

	return h(ctx, Request{in, body, what, pid})
}
func WrongSession() (int, any) {
	return http.StatusForbidden, refusal{"not_this_session", peer.PluginStrangerRetry.Milliseconds()}
}

// ClaimRefresh admits one forced discovery in a two-second window, even
// across concurrent mismatches. Ordinary discovery has its own cache.
func ClaimRefresh(reg *peer.PluginRegistry, now time.Time) bool {
	last := reg.Refreshed.Load()
	stamp := now.UnixNano()
	return stamp-last >= int64(2*time.Second) && reg.Refreshed.CompareAndSwap(last, stamp)
}

func (r Request) Ack(reg *peer.PluginRegistry) (int, any) {
	in := r.in
	reg.Acked(in.SessionID, r.pid, in.ID, peer.PluginAck{Submitted: in.Submitted, Reason: peer.ClipReason(in.Reason)})
	return http.StatusOK, map[string]bool{"ok": true}
}
func (r Request) Compact(reg *peer.PluginRegistry, start string, eligible func() bool) (int, bool) {
	phase, trigger := r.in.Phase, r.in.Trigger
	if !peer.ValidCompactionReport(phase, trigger) {
		return http.StatusBadRequest, false
	}
	if !eligible() {
		return http.StatusOK, false
	}
	switch phase {
	case "start":
		now := time.Now()
		reg.BeginCompaction(r.Session(), peer.PluginCompaction{Pid: r.pid, ProcStart: start, Trigger: trigger, Started: now}, now)
	case "end":
		reg.EndCompaction(r.Session(), r.pid)
	}
	return http.StatusOK, true
}

type deferredPoll struct {
	Messages []peer.PluginMessage `json:"messages"`
	Retry    int64                `json:"retry_ms"`
}

func Unserved() (int, any) {
	return http.StatusOK, deferredPoll{[]peer.PluginMessage{}, peer.PluginOtherRetry.Milliseconds()}
}

type Poll struct {
	reg                         *peer.PluginRegistry
	request                     Request
	poll                        chan peer.PluginDelivery
	done                        chan struct{}
	immediate                   *peer.PluginSettings
	permAuthChanged, allowPerms bool
	wait                        time.Duration
}

func (r Request) Begin(reg *peer.PluginRegistry, entrypoint string, canBridge func() bool) (p Poll, withdraw, changed bool) {
	in, pid := r.in, r.pid
	wait := peer.ClampPollWait(in.WaitMS)
	caps := peer.ParsePluginCaps(in.Capabilities)
	allowPerms := caps.Permissions && canBridge() && !in.ClassicPassedOver
	effort := peer.NormalizeObservedEffort(claude.IsDesktopEntrypoint(entrypoint), in.ObservedEffort, modelpool.EffortAuto, proto.EffortLevels)
	poll, done, immediate, permAuthChanged, changed := reg.Polled(
		in.SessionID, pid, peer.ClipReason(in.PluginVersion), peer.ClipReason(in.EngineVersion),
		caps, allowPerms, in.ClassicPassedOver, effort, time.Now(),
	)

	return Poll{reg, r, poll, done, immediate, permAuthChanged, allowPerms, wait}, permAuthChanged && in.ClassicPassedOver, changed
}
func (p Poll) Wait(ctx context.Context) peer.PluginDelivery {
	in, pid := p.request.in, p.request.pid
	poll, done, immediate, permAuthChanged, allowPerms, wait := p.poll, p.done, p.immediate, p.permAuthChanged, p.allowPerms, p.wait
	if immediate != nil {
		return peer.PluginDelivery{Messages: []peer.PluginMessage{}, Settings: immediate, Permissions: allowPerms, Elicitation: allowPerms}
	}
	if permAuthChanged {
		return peer.PluginDelivery{Messages: []peer.PluginMessage{}, Permissions: allowPerms, Elicitation: allowPerms}
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case d := <-poll:
		d.Permissions = p.reg.PermissionsAuthorized(in.SessionID, pid)
		d.Elicitation = d.Permissions
		return d
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
	if !p.reg.PollEnded(in.SessionID, poll, time.Now()) {
		select {
		case d := <-poll: // handed over as the poll ended
			d.Permissions = p.reg.PermissionsAuthorized(in.SessionID, pid)
			d.Elicitation = d.Permissions
			return d
		default:
		}
	}
	authorized := p.reg.PermissionsAuthorized(in.SessionID, pid)
	return peer.PluginDelivery{Messages: []peer.PluginMessage{}, Permissions: authorized, Elicitation: authorized}
}

// writeCCPluginHTTP marshals and writes one plugin HTTP response.
func writeCCPluginHTTP(c net.Conn, status int, body any) {
	b, _ := json.Marshal(body)
	peer.WriteHTTP(c, status, b)
}

// Candidate excludes spare, parked and unsupported Claude processes before
// consulting pane state or the managed-hook registry.
func Candidate(id, kind string, spare, parked bool) bool {
	return !spare && !parked && nodeclient.ValidSessionID(id) && (kind == "" || kind == "interactive" || kind == "bg")
}

type permissionBody struct {
	hookwire.Input
	ReqID  string `json:"req_id"`
	WaitMS int64  `json:"wait_ms"`
}

// Permission is the validated card input and the request identity kept
// across short HTTP waits. Elicitation does not need a tool name or key.
type Permission struct {
	in      hookwire.Input
	id, key string
	wait    time.Duration
}

func (p Permission) Input() hookwire.Input { return p.in }
func (p Permission) ID() string            { return p.id }
func (p Permission) Key() string           { return p.key }

func (p Permission) Wait(ctx context.Context, ready <-chan struct{}) bool {
	return await(ctx, ready, p.wait)
}

// Disposition is the next step after a resident entry wakes the current poll.
// Only an explicit decision with a payload can answer the request.
type Disposition struct {
	action      string
	hasDecision bool
}

func Resume(action string, hasDecision bool) Disposition {
	return Disposition{action, hasDecision}
}

// Retry keeps the original interaction for the next connection generation.
func (d Disposition) Retry() bool        { return d.action == "retry" }
func (d Disposition) SendDecision() bool { return d.action == "decide" && d.hasDecision }

func Passthrough() (int, any) {
	return http.StatusOK, map[string]string{"action": "passthrough"}
}

func (r Request) Permission(processCwd string) (Permission, bool) {
	var b permissionBody
	if json.Unmarshal(r.body, &b) != nil || !nodeclient.ValidSessionID(string(b.SessionID)) || !peer.ValidReqID(b.ReqID) || (r.route == "permission" && b.ToolName == "") {
		return Permission{}, false
	}
	in := b.Input
	in.Cwd = cmp.Or(in.Cwd, processCwd)
	if len(in.ToolInput) == 0 {
		in.ToolInput = hookwire.Payload("{}")
	}
	var key string
	if r.route == "permission" {
		in.HookEventName = "PermissionRequest"
		key = hooks.PermissionKey(in)
	} else {
		in.HookEventName = "Elicitation"
	}
	return Permission{in, b.ReqID, key, peer.ClampPollWait(b.WaitMS)}, true
}

type receipt struct {
	SessionID string          `json:"session_id"`
	ReqID     string          `json:"req_id"`
	ReqIDs    []string        `json:"req_ids"`
	ToolUseID string          `json:"tool_use_id"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	TurnID    string          `json:"turn_id"`
	AgentID   string          `json:"agent_id"`
	Reason    string          `json:"reason"`
}

// Receipt identifies a single completion, a turn, or an explicit list.
// A supplied request id takes precedence over a matching tool input.
func (r Request) Receipt() (receipt, bool) {
	var done receipt
	if json.Unmarshal(r.body, &done) != nil || !nodeclient.ValidSessionID(done.SessionID) {
		return receipt{}, false
	}
	return done, true
}

func (r receipt) TerminalApproval() bool { return r.Reason == "post_tool_use" }
func (r receipt) TurnComplete() bool     { return r.Reason == "turn_complete" }
func (r receipt) Key() string {
	if r.ToolName == "" || r.ReqID != "" || len(r.ReqIDs) != 0 {
		return ""
	}
	return hooks.PermissionKey(hookwire.Input{
		SessionID: wireids.SessionID(r.SessionID), AgentID: hookwire.AgentID(r.AgentID),
		ToolName: r.ToolName, ToolInput: hookwire.Payload(r.ToolInput),
	})
}
