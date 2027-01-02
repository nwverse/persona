package local

// preview.open's url mode (docs/web/preview.md "Remote URL browser", cross-machine link routing PR2): a tab of the
// Persona-managed remote browser showing an external http(s) URL, on the same preview stream protocol as a dev
// server preview. The URL is validated with netaddr.Validate (http/https only, cloud metadata always refused,
// private networks only with allow_private_network) and the tab enforces the same policy on every later top-frame
// navigation and popup while the proxy enforces it on every network connection.

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"sync"

	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// Hosts is one node's preview browsers: the local dev-server preview Host and the two Persona-managed remote URL
// browser Hosts (strict and private-network allowed), built on first use so a zero value works in tests. The two
// remote Hosts are separate browser instances so an allowance never leaks between tabs.
type Hosts struct {
	local         Host
	once          sync.Once
	remote        Host
	remotePrivate Host
	bridge        *previewInputBridge
}

func (h *Hosts) init() {
	h.once.Do(func() {
		h.remote = NewRemoteHost(false)
		h.remotePrivate = NewRemoteHost(true)
		h.bridge = newPreviewInputBridge()
		h.local.bridge = h.bridge
		h.remote.bridge = h.bridge
		h.remotePrivate.bridge = h.bridge
	})
}

// Open serves preview.open: url mode goes to the remote Host matching the private-network policy; port/path mode
// stays on the local dev-server preview.
func (h *Hosts) Open(ctx context.Context, params json.RawMessage, mux *streams.Mux, logf func(string, ...any)) (any, error) {
	h.init()
	return OpenPreview(ctx, params, mux, logf, &h.local, &h.remote, &h.remotePrivate)
}

// Close ends every preview browser this node started.
func (h *Hosts) Close() {
	h.init()
	h.local.Close()
	h.remote.Close()
	h.remotePrivate.Close()
}

// previewOpenParams is preview.open's request: either port/path (local dev server preview) or url with
// allow_private_network (remote browser), never both.
type previewOpenParams struct {
	ID                  string  `json:"id"`
	Tab                 string  `json:"tab"`
	Port                int     `json:"port"`
	Path                string  `json:"path"`
	URL                 string  `json:"url"`
	AllowPrivateNetwork bool    `json:"allow_private_network"`
	W                   int     `json:"w"`
	H                   int     `json:"h"`
	DPR                 float64 `json:"dpr"`
	Mobile              bool    `json:"mobile"`
}

// OpenPreview is the node's preview.open entry point: url mode goes to the remote browser Host matching the
// private-network policy; everything else stays on the local dev-server preview path unchanged.
func OpenPreview(ctx context.Context, params json.RawMessage, mux *streams.Mux, logf func(string, ...any), local, remote, remotePrivate *Host) (any, error) {
	var head struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(params, &head) == nil && head.URL != "" {
		var p previewOpenParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpc.Error{Code: nodeproto.CodeLinkURLInvalid, Message: "preview.open: bad request"}
		}
		host := remote
		if p.AllowPrivateNetwork {
			host = remotePrivate
		}
		if host == nil {
			return nil, &rpc.Error{Code: nodeproto.CodeLinkURLInvalid, Message: "preview.open: url mode is not available"}
		}
		return host.openURL(ctx, p, mux, logf)
	}
	if local == nil {
		return nil, errors.New("preview.open: no preview host")
	}
	return local.Open(ctx, params, mux, logf)
}

func (host *Host) openURL(ctx context.Context, p previewOpenParams, mux *streams.Mux, logf func(string, ...any)) (any, error) {
	if p.ID == "" || p.URL == "" {
		return nil, &rpc.Error{Code: nodeproto.CodeLinkURLInvalid, Message: "preview.open: need id and url"}
	}
	tab, err := normalizePreviewTab(p.Tab)
	if err != nil {
		return nil, &rpc.Error{Code: "invalid_argument", Message: err.Error()}
	}
	p.Tab = string(tab)
	if p.Port != 0 || p.Path != "" {
		return nil, &rpc.Error{Code: nodeproto.CodeLinkURLInvalid, Message: "preview.open: url and port/path are mutually exclusive"}
	}
	if host == nil || host.remote == nil || host.remote.allowPrivate != p.AllowPrivateNetwork {
		return nil, &rpc.Error{Code: nodeproto.CodeLinkURLInvalid, Message: "preview.open: url mode is not available"}
	}
	if _, err := netaddr.Validate(p.URL, p.AllowPrivateNetwork); err != nil {
		return nil, rpcPolicyError(err)
	}
	b, err := host.acquire(ctx, logf)
	if err != nil {
		if errors.Is(err, errNoBrowser) {
			return nil, &rpc.Error{Code: "no_browser", Message: err.Error()}
		}
		return nil, &rpc.Error{Code: "browser_failed", Message: err.Error()}
	}
	vp := previewViewport{w: p.W, h: p.H, dpr: p.DPR, mobile: p.Mobile}.clamp()
	t, err := b.newTabWith(ctx, vp, true)
	if err != nil {
		host.release(logf)
		return nil, &rpc.Error{Code: "browser_failed", Message: err.Error()}
	}
	t.remote = true
	t.allowPrivate = p.AllowPrivateNetwork
	t.proxyAuth = b.proxyAuth
	if _, err := host.bindPreviewTab(nodeproto.PreviewSessionID(p.ID), tab, t); err != nil {
		t.close()
		host.release(logf)
		return nil, &rpc.Error{Code: "failed", Message: err.Error()}
	}
	mine, theirs := net.Pipe()
	if err := mux.Open(p.ID); err != nil {
		mine.Close()
		theirs.Close()
		t.stopInputBridge()
		t.close()
		host.release(logf)
		return nil, err
	}
	mux.Start(p.ID, theirs)
	t.conn = mine
	go func() {
		defer host.release(logf)
		t.run(p.URL)
	}()
	return struct {
		Browser          string `json:"browser"`
		Mode             string `json:"mode"`
		EphemeralProfile bool   `json:"ephemeral_profile,omitempty"`
	}{b.name, "url", remoteBrowserEphemeralProfile(b)}, nil
}

func rpcPolicyError(err error) error {
	switch {
	case errors.Is(err, netaddr.ErrMetadataBlocked):
		return &rpc.Error{Code: nodeproto.CodeLinkMetadataBlocked, Message: netaddr.ErrMetadataBlocked.Error()}
	case errors.Is(err, netaddr.ErrPrivateBlocked):
		return &rpc.Error{Code: nodeproto.CodeLinkPrivateNetwork, Message: netaddr.ErrPrivateBlocked.Error()}
	default:
		return &rpc.Error{Code: nodeproto.CodeLinkURLInvalid, Message: netaddr.ErrInvalidURL.Error()}
	}
}

// remoteTopError applies the remote browser's navigation policy to a top-frame URL: only http and https (or
// about:blank), cloud metadata always refused, private/loopback/CGNAT/link-local only with allowPrivate.
func remoteTopError(raw string, allowPrivate bool) error {
	if raw == "about:blank" {
		return nil
	}
	pu, err := url.Parse(raw)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") {
		return netaddr.ErrInvalidURL
	}
	_, err = netaddr.Validate(raw, allowPrivate)
	return err
}

// authRequiredResponse builds the Fetch.continueWithAuth answer for a Fetch.authRequired challenge. Only the
// per-instance loopback proxy challenge ("Proxy") receives the proxy credential; a remote site's own "Server"
// challenge (or any challenge on a non-remote tab) is answered with Default, so the credential never reaches a
// remote origin.
func (t *previewTab) authRequiredResponse(requestID, source string) (map[string]any, bool) {
	if requestID == "" {
		return nil, false
	}
	challenge := map[string]any{"response": "Default"}
	if t.remote && source == "Proxy" && t.proxyAuth.user != "" && t.proxyAuth.pass != "" {
		challenge = map[string]any{
			"response": "ProvideCredentials",
			"username": t.proxyAuth.user,
			"password": t.proxyAuth.pass,
		}
	}
	return map[string]any{"requestId": requestID, "authChallengeResponse": challenge}, true
}

// sendBlocked tells the authenticated owning WebSocket why the remote browser refused a URL. The host and the full
// URL (when within MaxURLLength) are sent to that owning client so the panel can ask for one-shot private-network
// confirmation and navigate there again; hub audit rows still record host detail only (scheme, host, optional port),
// never path, query, fragment or userinfo. For scheme blocks, additive handoff fields offer a one-click handoff of
// the tab's current valid http(s) originating page URL through open-url; handoff_url never carries a custom scheme.
func (t *previewTab) sendBlocked(raw string, err error) {
	code := netaddr.MethodError(err)
	if code == "" {
		code = nodeproto.CodeLinkURLInvalid
	}
	msg := map[string]any{"t": "blocked", "code": code, "error": err.Error()}
	if pu, perr := url.Parse(raw); perr == nil && pu.Hostname() != "" {
		msg["host"] = pu.Hostname()
	}
	if raw != "" && len(raw) <= netaddr.MaxURLLength {
		msg["url"] = raw
	}
	handoff := classifyBlockedHandoff(raw, t.url, t.allowPrivate)
	if handoff.IncludeEligible {
		msg["handoff_eligible"] = handoff.Eligible
	}
	if handoff.Reason != "" {
		msg["handoff_reason"] = handoff.Reason
	}
	if handoff.Eligible && handoff.URL != "" {
		msg["handoff_url"] = handoff.URL
	}
	t.send(msg)
}
