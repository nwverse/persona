package previeworigin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/preview"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

const (
	// previewOpenWait covers starting the browser on the computer (a second or two, more on a slow disk).
	previewOpenWait = 40 * time.Second
	// previewReadLimit: what the web sends is input and short commands.
	previewReadLimit = 1 << 20
)

// NodeInfo is the node handshake facts previewable inspects.
type NodeInfo = nodeInfo

type nodeInfo struct {
	Protocol     int
	Version      string
	Capabilities []string
}

// Machine is the root's machine adapter for one request. ConfigName is the configured name used in refusals; Name is
// the display name attached to relayed node errors. The functions are bound to that machine.
type Machine = machine

type machine struct {
	ConfigName  string
	Name        func() string
	Info        func() NodeInfo
	PortAllowed func(port int) bool
	PortStreams func() *streams.Mux
	Call        func(ctx context.Context, method string, params any, out any) error
}

// Deps binds the preview routes to the hub root's machine resolution, relay tracking and stream ids.
type Deps = deps

type deps struct {
	// WithMachine resolves {mid}, answers the unknown-machine error and attaches the machine to error bodies.
	WithMachine func(next func(http.ResponseWriter, *http.Request, Machine)) http.HandlerFunc
	// Grant serves POST …/preview/grant; its state and one-time codes stay in the root preview-origin handler.
	Grant http.HandlerFunc
	// Full reports whether the request's credential may start servers and open previews.
	Full func(r *http.Request) bool
	// UserDeviceWrite reports whether the request comes from one of the owner's own signed-in full devices (the same
	// check /open-url uses). URL previews require it; nil refuses every url preview. Port previews keep using Full.
	UserDeviceWrite func(r *http.Request) bool
	// TrackRelayed keeps a relayed request under its credential until untrack is called.
	TrackRelayed func(r *http.Request) (*http.Request, func())
	// CallErr maps a node/RPC failure to the same response as every other relayed hub call.
	CallErr func(w http.ResponseWriter, r *http.Request, err error)
	// StreamID mints an id in the root's hub-wide stream sequence.
	StreamID func() string
	// MaxStreams is the per-machine stream ceiling.
	MaxStreams int
	// Audit records a security-sensitive remote URL preview attempt with the JSON detail already marshalled. detail
	// contains host-only fields; the handler never puts the full URL (query, fragment, userinfo) into it.
	Audit func(r *http.Request, machineID, action string, detail []byte)
	// Resolver overrides DNS lookup for the URL policy (tests); nil uses the system resolver.
	Resolver netaddr.Resolver
}

// StartRequest is POST …/preview/start's body.
type StartRequest = startRequest

type startRequest struct {
	Cwd       string `json:"cwd"`
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
	Kind      string `json:"kind"`
}

// RegisterRoutes mounts the dev-server preview API on the app API mux. The isolated preview-origin Host handler is
// separate; these are the signed-in machine routes.
func RegisterRoutes(api *http.ServeMux, deps Deps) {
	api.HandleFunc("GET /api/v1/machines/{mid}/preview/servers", deps.WithMachine(previewServers(deps)))
	api.HandleFunc("POST /api/v1/machines/{mid}/preview/start", deps.WithMachine(previewStart(deps)))
	api.HandleFunc("GET /api/v1/machines/{mid}/preview/connect", deps.WithMachine(previewConnect(deps)))
	api.HandleFunc("POST /api/v1/machines/{mid}/preview/rtc/signal", deps.WithMachine(previewRTCSignal(deps)))
	api.HandleFunc("POST /api/v1/machines/{mid}/preview/grant", deps.Grant)
}

// previewable refuses (and says so) a machine whose node has no previews: one from before them.
func previewable(w http.ResponseWriter, m Machine) bool {
	info := m.Info()
	if slices.Contains(info.Capabilities, nodeproto.Preview) || (info.Protocol == 0 && info.Version == "") { // "": a test's or a dev node
		return true
	}
	apierr.WriteCode(w, http.StatusConflict, proto.CodeNodeOutdated,
		fmt.Errorf("%s: update Persona on this computer to preview its dev servers", m.ConfigName))
	return false
}

// previewServers is GET …/preview/servers?cwd=: the dev servers of a session's folder (its .claude/launch.json).
func previewServers(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		cwd := r.URL.Query().Get("cwd")
		if cwd == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("cwd is required"))
			return
		}
		if !previewable(w, m) {
			return
		}
		out, ok := callNode(w, r, m, deps, "preview.servers", map[string]any{"cwd": cwd}, 15*time.Second)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	}
}

// previewStart is POST …/preview/start {cwd, name, workspace, kind}: run a launch.json entry in a new terminal tab of
// the workspace. The user saw its command and confirmed it in the panel.
func previewStart(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		if !deps.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("this device cannot start servers"))
			return
		}
		var body StartRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeBodyErr(w, err, errors.New("cwd, name and workspace are required"))
			return
		}
		if body.Cwd == "" || body.Name == "" || body.Workspace == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("cwd, name and workspace are required"))
			return
		}
		if !previewable(w, m) {
			return
		}
		out, ok := callNode(w, r, m, deps, "preview.start", body, 30*time.Second)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	}
}

// previewConnect is GET …/preview/connect with either a dev-server preview (?port=&path=) or a remote URL browser
// (?url=&allow_private_network=1), never both (docs/web/preview.md). Refused before the upgrade: 403 (a device that
// cannot, a port not allowed, a URL blocked by the link policy), 400 (bad parameters), 409 node_outdated, 503
// (offline), 429. After it, when the node cannot open the preview: an error message {t: "error", code, error} and the
// close (codes port_gone, no_browser, browser_failed, offline, failed, link_*).
func previewConnect(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		q := r.URL.Query()
		if rawURL := q.Get("url"); rawURL != "" {
			previewConnectURL(deps, w, r, m, q, rawURL)
			return
		}
		port, err := strconv.Atoi(q.Get("port"))
		if err != nil || port <= 0 || port > 65535 {
			apierr.Write(w, http.StatusBadRequest, errors.New("bad port"))
			return
		}
		if !deps.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("this device cannot open previews"))
			return
		}
		if !m.PortAllowed(port) {
			apierr.Write(w, http.StatusForbidden, fmt.Errorf("port %d is not an agent's and was not opened", port))
			return
		}
		if !previewable(w, m) {
			return
		}
		servePreview(deps, w, r, m, q, func(id string, q url.Values) map[string]any {
			num := func(k string) float64 { f, _ := strconv.ParseFloat(q.Get(k), 64); return f }
			return map[string]any{
				"id": id, "port": port, "path": q.Get("path"), "w": int(num("w")), "h": int(num("h")), "dpr": num("dpr"), "mobile": q.Get("mobile") == "1",
			}
		}, nil)
	}
}

// previewConnectURL is the url mode: the hub validates the URL policy and audited host before the upgrade and before
// the node is called; only a preview_url_v1 node serves it. The raw URL (query, fragment, userinfo) never enters the
// audit row or a log line.
func previewConnectURL(deps Deps, w http.ResponseWriter, r *http.Request, m Machine, q url.Values, rawURL string) {
	mid := r.PathValue("mid")
	allowRaw := q.Get("allow_private_network")
	allowPrivate := allowRaw == "1" || allowRaw == "true"
	audit := func(action string, detail map[string]any) {
		if deps.Audit == nil {
			return
		}
		if raw, err := json.Marshal(detail); err == nil {
			deps.Audit(r, mid, action, raw)
		}
	}
	if (allowRaw != "" && !allowPrivate) || q.Get("port") != "" || q.Get("path") != "" {
		audit("preview_url_blocked", map[string]any{"outcome": "invalid_request"})
		apierr.Write(w, http.StatusBadRequest, errors.New("url previews take url and allow_private_network only, not port or path"))
		return
	}
	if deps.UserDeviceWrite == nil || !deps.UserDeviceWrite(r) {
		audit("preview_url_blocked", map[string]any{"outcome": "forbidden"})
		apierr.Write(w, http.StatusForbidden, errors.New("only your own signed-in devices can open previews"))
		return
	}
	var opts []netaddr.Option
	if deps.Resolver != nil {
		opts = append(opts, netaddr.WithResolver(deps.Resolver))
	}
	dec, err := netaddr.Validate(rawURL, allowPrivate, opts...)
	detail := map[string]any{"private_network": allowPrivate}
	if dec != nil {
		for k, v := range dec.AuditHost() {
			detail[k] = v
		}
	}
	if err != nil {
		action, status, code := previewURLHTTPError(err)
		detail["reason"] = action
		detail["outcome"] = action
		audit("preview_url_blocked", detail)
		previewConnectURLRefusal(w, r, status, code, err)
		return
	}
	if outdated := previewURLOutdated(m); outdated != nil {
		detail["outcome"] = "node_outdated"
		audit("preview_url_blocked", detail)
		previewConnectURLRefusal(w, r, http.StatusConflict, proto.CodeNodeOutdated, outdated)
		return
	}
	servePreview(deps, w, r, m, q, func(id string, q url.Values) map[string]any {
		num := func(k string) float64 { f, _ := strconv.ParseFloat(q.Get(k), 64); return f }
		return map[string]any{
			"id": id, "url": rawURL, "allow_private_network": allowPrivate,
			"w": int(num("w")), "h": int(num("h")), "dpr": num("dpr"), "mobile": q.Get("mobile") == "1",
		}
	}, func(err error) {
		if err != nil {
			// The failure row keeps the same host-only detail as the opened row (scheme, host, optional port) plus
			// the node code; no path, query, fragment or userinfo.
			d := withOutcome(detail, "error")
			var re *rpc.Error
			if errors.As(err, &re) && re.Code != "" {
				d["node_code"] = re.Code
			}
			audit("preview_url_failed", d)
			return
		}
		audit("preview_url", withOutcome(detail, "opened"))
	})
}

// previewURLOutdated reports why a node cannot serve URL previews: one from before preview_url_v1.
func previewURLOutdated(m Machine) error {
	info := m.Info()
	if slices.Contains(info.Capabilities, nodeproto.PreviewURL) || (info.Protocol == 0 && info.Version == "") { // "": a test's or a dev node
		return nil
	}
	return fmt.Errorf("%s: update Persona on this computer to use its in-app browser", m.ConfigName)
}

// isWebSocketUpgrade reports whether the request asks for a WebSocket upgrade. A browser cannot read an HTTP refusal
// of a WebSocket, so URL-mode policy and capability refusals after format/auth checks answer with an error frame
// once the upgrade succeeds; plain HTTP requests keep the JSON status response.
func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// previewConnectURLRefusal refuses a URL preview: a WebSocket upgrade receives one structured error frame and closes
// without calling the node; a plain HTTP request receives the usual JSON error status and code.
func previewConnectURLRefusal(w http.ResponseWriter, r *http.Request, status int, code string, err error) {
	if !isWebSocketUpgrade(r) {
		apierr.WriteCode(w, status, code, err)
		return
	}
	c, acceptErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if acceptErr != nil {
		return
	}
	defer c.CloseNow()
	previewRefuse(r.Context(), c, code, err)
}

func previewURLHTTPError(err error) (action string, status int, code string) {
	switch {
	case errors.Is(err, netaddr.ErrMetadataBlocked):
		return "metadata_blocked", http.StatusForbidden, "link_metadata_blocked"
	case errors.Is(err, netaddr.ErrPrivateBlocked):
		return "private_blocked", http.StatusForbidden, "link_private_network_blocked"
	default:
		return "invalid_url", http.StatusBadRequest, "link_url_invalid"
	}
}

func withOutcome(detail map[string]any, outcome string) map[string]any {
	out := make(map[string]any, len(detail)+1)
	for k, v := range detail {
		out[k] = v
	}
	out["outcome"] = outcome
	return out
}

// servePreview upgrades the WebSocket, opens the node stream through preview.open with the params build returns and
// pumps frames until either side ends. onOpen, when set, observes the preview.open result.
func servePreview(deps Deps, w http.ResponseWriter, r *http.Request, m Machine, q url.Values, build func(id string, q url.Values) map[string]any, onOpen func(error)) {
	mux := m.PortStreams()
	if mux == nil {
		apierr.Write(w, http.StatusServiceUnavailable, fmt.Errorf("%s: %w", m.ConfigName, apierr.ErrOffline))
		return
	}
	if mux.Len() >= deps.MaxStreams {
		apierr.Write(w, http.StatusTooManyRequests, errors.New("too many connections to this machine"))
		return
	}
	// Use the pre-trackRelayed request for the client-close decision so a revoked relay child context is not read as
	// a 499 client disconnect (#19729 review r4).
	clientReq := r
	r, untrack := deps.TrackRelayed(r)
	defer untrack()
	if err := r.Context().Err(); err != nil {
		deps.CallErr(w, clientReq, err)
		return
	}
	// Upgraded before the node is asked: a browser cannot read why a WebSocket was refused, and opening can fail
	// for reasons the panel has to say (no browser on that computer, the server stopped). Those come as an error
	// message, then the close.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	stopClose := context.AfterFunc(r.Context(), func() { _ = c.CloseNow() })
	defer stopClose()
	id := deps.StreamID()
	if err := mux.Open(id); err != nil {
		if onOpen != nil {
			onOpen(err)
		}
		previewRefuse(r.Context(), c, "offline", err)
		return
	}
	octx, cancel := context.WithTimeout(r.Context(), previewOpenWait)
	var opened struct {
		Browser          string `json:"browser"`
		EphemeralProfile bool   `json:"ephemeral_profile"`
	}
	err = m.Call(octx, proto.MethodPreviewOpen, build(id, q), &opened)
	cancel()
	if onOpen != nil {
		onOpen(err)
	}
	if err != nil {
		mux.Abort(id, err)
		code := "failed"
		var re *rpc.Error
		if errors.As(err, &re) && re.Code != "" {
			code = re.Code
		} else if errors.Is(err, apierr.ErrOffline) {
			code = "offline"
		}
		previewRefuse(r.Context(), c, code, err)
		return
	}
	c.SetReadLimit(previewReadLimit)
	mine, theirs := net.Pipe()
	mux.Start(id, theirs)
	ctx, done := context.WithCancel(r.Context())
	defer done()
	defer mine.Close()
	go func() { // the web's messages, framed for the node
		defer done()
		for {
			typ, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			kind := preview.Text
			if typ == websocket.MessageBinary {
				kind = preview.Binary
			}
			if preview.WriteFrame(mine, kind, b) != nil {
				return
			}
		}
	}()
	go func() { // the node's frames, as messages
		defer done()
		br := bufio.NewReaderSize(mine, 64<<10)
		for {
			kind, b, err := preview.ReadFrame(br)
			if err != nil {
				return
			}
			typ := websocket.MessageText
			if kind == preview.Binary {
				typ = websocket.MessageBinary
			} else if opened.EphemeralProfile {
				b = withEphemeralProfile(b)
			}
			if c.Write(ctx, typ, b) != nil {
				return
			}
		}
	}()
	<-ctx.Done()
	if err := r.Context().Err(); err != nil {
		_ = c.CloseNow()
		mux.Abort(id, err)
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

// callNode relays one preview request to the node with the caller's timeout and the root's error mapping.
func callNode(w http.ResponseWriter, r *http.Request, m Machine, deps Deps, method string, params any, timeout time.Duration) (json.RawMessage, bool) {
	w = apierr.WithMachine(w, m.Name())
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	var out json.RawMessage
	if err := m.Call(ctx, method, params, &out); err != nil {
		deps.CallErr(w, r, err)
		return nil, false
	}
	return out, true
}

func writeRawJSON(w http.ResponseWriter, out json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

// previewRefuse tells the web why its preview did not open, and closes.
func previewRefuse(ctx context.Context, c *websocket.Conn, code string, err error) {
	b, _ := json.Marshal(map[string]any{"t": "error", "code": code, "error": err.Error()})
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = c.Write(wctx, websocket.MessageText, b)
	_ = c.Close(websocket.StatusNormalClosure, code)
}

// withEphemeralProfile adds the additive ephemeral_profile flag to a node's ready message so clients can warn that
// the remote browser profile is ephemeral. Other frames and older nodes (no flag) are forwarded unchanged.
func withEphemeralProfile(frame []byte) []byte {
	var msg map[string]json.RawMessage
	if json.Unmarshal(frame, &msg) != nil || string(msg["t"]) != `"ready"` {
		return frame
	}
	msg["ephemeral_profile"] = json.RawMessage("true")
	merged, err := json.Marshal(msg)
	if err != nil {
		return frame
	}
	return merged
}
