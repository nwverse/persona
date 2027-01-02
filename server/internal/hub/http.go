package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	devicerelay "github.com/nwverse/persona/server/internal/hub/device/relay"
	"github.com/nwverse/persona/server/internal/hub/extterminal"
	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/files/servemime"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/lookupload"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/reviewshares"
	"github.com/nwverse/persona/server/internal/hub/routeowner/lists"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/hub/startplan"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// nodeOutdated recognizes the historical unknown-method prefix independently of its RPC code.
func (h *Hub) nodeOutdated(w http.ResponseWriter, r *http.Request, err error, key string, args i18n.Args) bool {
	var re *rpc.Error
	if key == "" || !errors.As(err, &re) || !strings.HasPrefix(re.Message, "unknown method") {
		return false
	}
	writeErrCode(routeLanguageWriter{ResponseWriter: w, language: h.requestLang(r)}, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err(key, args))
	return true
}

func (h *Hub) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", h.health)
	mux.HandleFunc("GET /api/v1/ready", h.ready)
	mux.HandleFunc("GET /api/v1/health/deep", h.healthDeep)
	mux.HandleFunc("GET /healthz", h.healthz)
	passwordAPI, browserAPI := h.passwordLoginHandler(), h.browserLoginHandler()
	mux.Handle("POST /api/v1/web-boot-errors", httpauth.NewWebBootErrorHandler(authSourceKey, maskedSource, h.logf))
	h.registerPasswordLoginRoutes(mux, passwordAPI)
	h.registerBrowserLoginRoutes(mux, browserAPI)
	h.extensionLoopbackAuthRoutes(mux)
	api := http.NewServeMux()
	h.apiMux = api
	h.registerAPIRoutes(api)
	// Members check ingress before forwarding to the center's shared API.
	authedAPI := h.quiesceGate(h.extensionAPIs(jsonRouteErrors(api), api))
	h.mesh.localAuthedAPI.Store(authedAPI)
	protected := h.artifactOwner().CenterArtifacts(h.sharing().CenterSharing(h.requestAuth().Wrap(authedAPI)))
	centerAPI := h.centerSignInIdentity(httpauth.CenterLogins(browserAPI, passwordAPI, protected))
	h.mesh.centerAPI.Store(centerAPI)
	appAPI := h.gate(h.memberForward(centerAPI))
	h.busRoutes(mux)
	h.managerJoinRoutes(mux)
	h.managerInstallRoutes(mux) // GET /i/<code>: the install script (managers_install.go)
	reviewshares.RegisterPageRoutes(mux, h.serveReviewSite)
	mux.Handle("/api/", appAPI)
	mux.Handle("/", h.adminRoutes(mux, appAPI, h.webHandler(filepath.Join(h.cfg.dir, "web"))))
	local := h.plaintextLoopbackOnly(h.peerComponent().LinkTunnelDispatcher(jsonRouteErrors(mux)))
	shared := h.artifactOwner().Dispatcher(h.sharing().SharingDispatcher(local))
	root := h.previewDispatcher(h.outerLayers(h.privateNetworkOnly(shared)))
	probe := h.readOnlySessionDeps().ProbeHandler(webApp(filepath.Join(h.cfg.dir, "web"), nil))
	root = httpauth.ProbeIngress(root, h.privateNetworkOnly(h.plaintextLoopbackOnly(h.transportGate(probe))))
	tunnelBase := hubedge.IdleBodies(root)
	h.tunnel.Handler.Store(&tunnelBase)
	return root
}

func (h *Hub) registerAPIRoutes(api *http.ServeMux) {
	if h.upd != nil {
		updateprogram.RegisterRoutes(api, h.upd.RoutesDeps())
	}
	api.HandleFunc("GET /api/v1/hub/errors/summary", h.hubErrorSummary)
	api.HandleFunc("GET /api/v1/hub/traces", h.hubTraces)
	api.HandleFunc("GET /api/v1/hub/traces/{id}", h.hubTraces)
	register := func(groups ...func(*http.ServeMux)) {
		for _, routes := range groups {
			routes(api)
		}
	}
	httpauth.RegisterRecoveryRoutes(api, httpauth.RecoveryDeps{
		Service: h.recoveryForRequest,
		Principal: func(r *http.Request) (string, bool) {
			who := principalOf(r.Context())
			return who.ID, who.facts().Full()
		},
		Logf: h.logf,
	})
	register(h.changelogRoutes, h.machineRoutes, h.machineSSHRoutes, h.machineTrustRoutes, h.machineRenameRoutes)
	machineremove.RegisterRoutes(api, h.machineRemoveDeps())
	sharing := h.sharing()
	register(h.deviceRoutesRelayed, sharing.SharingRoutes, sharing.RegisterSiteRoutes)
	reviewshares.RegisterOwnerRoutes(api, h.reviewOwnerDeps())
	h.artifactOwner().RegisterOwnerRoutes(api)
	h.artifactOwner().RegisterStateRoutes(api)
	register(h.fileRoutes, h.machineFileRoutes, h.gitRoutes)
	register(h.agentSettingsRoutes, h.sessionRoutes, h.paneRoutes, h.nodeDoctorRoutes)
	register(h.machineProcRoutes, h.machineToolchainRoutes, h.machineServicesRoutes, h.machineNetworkRoutes, h.machineStorageRoutes, h.nodeUpdateRelayRoutes)
	api.HandleFunc("GET /api/v1/interactions", func(w http.ResponseWriter, r *http.Request) {
		pendingCards, _ := h.reported.cards.Snapshot()
		ixs := visibleInteractions(pendingCards, h.requestHasElicitation(r))
		if !h.requestHasApprovalMirrors(r) {
			ixs = slices.DeleteFunc(ixs, func(ix proto.Interaction) bool { return ix.MirrorOf != "" })
		}
		ixs = h.sessionAccess().FilterCards(r, ixs, func(ix proto.Interaction) bool { return extsocket.HiddenFromExtensions(ix, h.extensionSessionSpace) })
		writeJSON(w, map[string]any{"interactions": h.withMuted(h.toldTo(r).Cards(ixs))})
	})
	api.HandleFunc("GET /api/v1/ops/{id}", h.getClientOp)
	register(h.fleetRoutesRelayed, h.phoneWriteRoutes, h.phonePrimaryRoutes, h.deviceRoutes)
	push.RegisterRoutes(api, h.push.DeviceRoutes())
	push.RegisterWebPushRoutes(api, h.push.WebRoutes(webPushCredential))
	register(h.live.routes, h.metricsRoutesRelayed, h.lockTestRoutes)
	register(h.assistantRoutes, h.readSettingsRoutes, h.pinRoutes, h.notifyRoutes, h.pushGradingLegacyRoutes)
	push.RegisterGradingRoutes(api, h.pushGradingDeps())
	register(h.accountLanguageRoutes, h.fleetAutonomyRoutes)
	httpauth.RegisterDevicePrefRoutes(api, devicePrefsHubHost{h})
	personas.RegisterRoutes(api, h.personaDeps())
	lookupload.RegisterRoutes(api, h.lookUploadDeps())
	register(h.usageRoutesRelayed, h.transferRoutesRelayed, h.inboxRoutesRelayed, h.extensionRoutesRelayed, h.contentSearchRouteRelayed)
	api.HandleFunc("GET /api/v1/ws", h.serveWS)
	register(h.tokenRoutes, h.readOnlySessionRoutes, h.portRoutes, h.pairRoutes, func(api *http.ServeMux) {
		httpauth.RegisterLinkRoutingRoutes(api, httpauth.NewLinkRouting(func(fn func(http.ResponseWriter, *http.Request, httpauth.LinkMachine)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				fn(w, r, httpauth.MachineAdapter(m.call, m.announces))
			})
		}, func(r *http.Request) bool { return principalOf(r.Context()).facts().UserDeviceWrite() }, func(r *http.Request, mid string) string { return principalOf(r.Context()).ID + "|" + mid }, h.auditRequest, callErr))
	})
	previeworigin.RegisterRoutes(api, h.previewDeps())
	register(h.managerRoutes, h.linkRoutes, h.publicRoutes, h.androidAppRoutes, h.peerRoutes, h.runtimeCLIRoutes)
	register(h.componentRoutes)
}

// auditRequest records a security-sensitive machine action as the actor behind the request's credential.
func (h *Hub) auditRequest(r *http.Request, id, action string, raw []byte) {
	h.machineTrust().Audit(r.Context(), id, action, principalOf(r.Context()).machineCaller().Actor, raw)
}

func (h *Hub) outerLayers(routes http.Handler) http.Handler {
	return httpauth.AuthMarks(compatibilityRequests(gzipResponses(h.logf, logRequests(h, recoverPanics(h, routes)))))
}

type statusWriter struct {
	http.ResponseWriter
	status          int
	securityFailure bool
	lang            i18n.Lang
	why             string // what the hub's own server error said, for its request line (NoteError)
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	httpauth.NoteHubAuthStatus(s.Header(), code, s.securityFailure)
	s.ResponseWriter.WriteHeader(code)
}

// NoteError captures the hub's own error details without inspecting a relayed response.
func (s *statusWriter) NoteError(status int, body map[string]any) {
	if status >= 500 {
		s.why = loggedError(body)
	}
}

// Lang is the request's language: apierr writes an i18n.Message error in it.
func (s *statusWriter) Lang() i18n.Lang { return s.lang }

// Unwrap lets websocket.Accept reach the underlying Hijacker.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (h *Hub) hubTraces(w http.ResponseWriter, r *http.Request) {
	h.bus.mu.Lock()
	targets := make([]hubhealth.TraceManagerTarget, 0, len(h.bus.current))
	for id, conn := range h.bus.current {
		if conn == nil || conn.ident.Role == bus.RoleComponent {
			continue
		}
		c := conn
		targets = append(targets, hubhealth.NewTraceManagerTarget(id, func(ctx context.Context, q assistantwire.TraceQuery) (assistantwire.TraceQueryResult, error) {
			var out assistantwire.TraceQueryResult
			err := c.Call(ctx, assistantwire.MethodDebugTraceQuery, q, &out)
			return out, err
		}))
	}
	h.bus.mu.Unlock()
	hubhealth.ServeTraceQuery(w, r, h.hubID(), nil, targets)
}

// logRequests records the safe query shape, status and request ID for failed and slow requests.
func logRequests(h *Hub, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		client := headerClient(r)
		rctx, slot := causaltrace.BeginRequest(context.WithValue(r.Context(), requestClientKey{}, client))
		id := requestID(r.Header.Get("X-Client-Request-Id"))
		w.Header().Set("X-Request-Id", id)
		// the language of this response's text for people: its Accept-Language, else the user's (locale.go)
		lang := i18n.FromRequest(r).Or(h.userLang())
		r = r.WithContext(i18n.With(rctx, lang))
		sw := &statusWriter{ResponseWriter: w, status: 200, lang: lang}
		next.ServeHTTP(sw, r)
		snap := hubhealth.RequestSnapshot(slot, r.Pattern, sw.status, start, func() bool { return h.sourceOf(r) != sourcePublic })
		if !longLived(r) {
			hubhealth.FinishHTTPRequestSpan(nil, snap, h.hubID(), loggedPath(r.URL.Path), sw.status, start)
		}
		// Auth and ingress refusals are logged by securityError (masked, rate limited), WebSocket ones included.
		if !sw.securityFailure && (sw.status >= 400 || (!longLived(r) && time.Since(start) > 2*time.Second)) {
			path, hideQuery := requestLogPath(r.URL.Path)
			if !hideQuery {
				path = r.URL.EscapedPath() + httpauth.LoggedQueryShape(r.URL.RawQuery)
			}
			why := ""
			if sw.status >= 500 {
				why = sw.why
			}
			traceSuffix := ""
			if snap.ClientObserved() {
				traceSuffix = fmt.Sprintf(" trace_id=%s lineage_id=%s", snap.TraceID(), snap.LineageID())
			}
			if client.Platform != "" {
				h.logf("[%s] %s %s -> %d (%s) client=%q%s%s", id, r.Method, path, sw.status, time.Since(start).Round(time.Millisecond), client.Platform+"/"+client.Version, why, traceSuffix)
			} else {
				h.logf("[%s] %s %s -> %d (%s)%s%s", id, r.Method, path, sw.status, time.Since(start).Round(time.Millisecond), why, traceSuffix)
			}
		}
	})
}

// loggedErrorText bounds the text a server error's request line shows.
const loggedErrorText = 300

// loggedError formats a bounded single-line code and detail for a hub-generated error.
func loggedError(body map[string]any) string {
	return hubhealth.FormatLoggedError(body, loggedErrorText)
}

// loggedPath is a request's path as the log may show it, with share capabilities and install codes masked.
func loggedPath(p string) string {
	path, _ := requestLogPath(p)
	return path
}

// requestLogPath also tells the request logger when to omit the query on a credential-bearing route.
func requestLogPath(p string) (path string, hideQuery bool) {
	for _, prefix := range []string{"/share/", publicshare.AgentSharePrefix, assistantwire.HealthCatalogMediaPrefix} {
		if strings.HasPrefix(p, prefix) {
			return prefix + "<capability>", true
		}
	}
	if prefix, ok := artifactrules.CapabilityPathPrefix(p); ok {
		return prefix + "<capability>", true
	}
	if strings.HasPrefix(p, publicshare.PagePrefix) || strings.HasPrefix(p, publicshare.Prefix) {
		return publicshare.RedactPath(p), true
	}
	if rest, ok := strings.CutPrefix(p, federation.InstallScriptPath); ok {
		code, tail, _ := strings.Cut(rest, "/")
		if code != "" {
			if tail != "" {
				tail = (&url.URL{Path: "/" + tail}).EscapedPath()
			}
			return federation.InstallScriptPath + "<code>" + tail, true
		}
		return p, true
	}
	return p, false
}

func longLived(r *http.Request) bool {
	if r.Method == http.MethodConnect {
		return true
	}
	path := r.URL.Path
	return path == "/api/v1/ws" || path == link.Path || path == link.StreamPath || path == bus.Path ||
		strings.HasPrefix(path, "/api/v1/plugins/") || strings.HasPrefix(path, "/api/v1/extensions/") || strings.HasSuffix(path, "/connect") ||
		isAssistantSocket(r)
}

// requestID keeps a client's id if it is a short token (it lands in logs), else makes one.
func requestID(client string) string {
	if n := len(client); n >= 4 && n <= 32 && strings.Trim(client, "0123456789abcdefABCDEF-") == "" {
		return client
	}
	return randomHex(4)
}

func writeJSON(w http.ResponseWriter, v any) { apierr.WriteJSON(w, v) }

// marshalItems preserves literal HTML characters to keep transcript responses compact.
func marshalItems(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := itemsEncoder(&b).Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// writeItemsJSON is writeJSON for a body of transcript items (marshalItems).
func writeItemsJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = itemsEncoder(w).Encode(v)
}

func itemsEncoder(w io.Writer) *json.Encoder {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func (h *Hub) withMachine(fn func(http.ResponseWriter, *http.Request, *Machine)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := h.reg().MachineByID(r.PathValue("mid"))
		if m == nil {
			writeErr(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
			return
		}
		if m.conversationDeleted(r.PathValue("sid")) {
			writeErrCode(w, http.StatusGone, "conversation_deleted", i18n.Err("assistant-conversation_delete.deleted"))
			return
		}
		w = apierr.WithMachine(w, m.name())
		if sid := r.PathValue("sid"); sid != "" {
			w = m.conversations.Writer(w, sid, m.conversationDeleted)
		}
		fn(w, r, m)
	}
}

func callErr(w http.ResponseWriter, r *http.Request, err error) {
	if writeClientClosedRequest(w, r) {
		return
	}
	callErrNoRequest(w, err)
}

func writeClientClosedRequest(w http.ResponseWriter, r *http.Request) bool {
	// A 499 requires cancellation of the original request, even if a downstream operation was canceled.
	if r != nil && errors.Is(r.Context().Err(), context.Canceled) {
		w.WriteHeader(statusClientClosedRequest)
		return true
	}
	return false
}

func callErrNoRequest(w http.ResponseWriter, err error) {
	if errors.Is(err, errManagerOffline) { // the manager that carries the machine is not there (devices_link.go)
		body := apierr.CodeBody(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		apierr.AttachMachineUserMessage(w, body, "apierr-apierr.manager_offline_machine", "apierr-apierr.manager_offline")
		writeErrorBody(w, http.StatusServiceUnavailable, body)
		return
	}
	apierr.Call(w, err)
}

// statusClientClosedRequest is the de facto status (nginx's 499) for a request its client gave up on before the answer.
const statusClientClosedRequest = 499

// Kept for the archived-sessions handler, which shares the same error mapping.
var readCallErr = callErr

// callNode relays a raw JSON result and keeps each caller's timeout and error mapping.
func (h *Hub) callNode(w http.ResponseWriter, r *http.Request, m *Machine, method string, params any, timeout time.Duration, outdated string, args i18n.Args, handle ...func(error) bool) (json.RawMessage, bool) {
	w = apierr.WithMachine(w, m.name())
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if strings.HasPrefix(method, "git.") {
		var err error
		method, params, err = backendGitTarget(r, method, params)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return nil, false
		}
	}
	var out json.RawMessage
	if err := m.call(ctx, method, params, &out); err != nil {
		if h.nodeOutdated(w, r, err, outdated, args) {
			return nil, false
		}
		for _, f := range handle {
			if f(err) {
				return nil, false
			}
		}
		callErr(w, r, err)
		return nil, false
	}
	return out, true
}

func writeRawJSON(w http.ResponseWriter, out json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

// proxy forwards a GET to the machine's node and returns its result verbatim.
func (h *Hub) proxy(method string, params func(*http.Request) any) http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		var p any = map[string]any{}
		if params != nil {
			p = params(r)
		}
		out, ok := h.callNode(w, r, m, method, p, 30*time.Second, "", nil)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	})
}

func (h *Hub) formatHTTPItems(r *http.Request, rows []proto.Item) []proto.Item {
	lang := h.requestLang(r)
	return transcripttext.ClientItems(lang, h.requestDraws(r), transcripttext.Items(lang, h.toldTo(r).Items(h.withInjected(rows))))
}

// markSettledReplyPlaceholders asks the owning manager's feed for the recovery notice while no kept answer holds
// (transcripttext.Notices). The manager stays the source of recovery; the hub only changes the client projection.
func (h *Hub) markSettledReplyPlaceholders(ctx context.Context, m *Machine, sid string, rows []proto.Item) []proto.Item {
	if m == nil || sid == "" || len(rows) == 0 {
		return rows
	}
	row, listed := m.session(sid)
	if !listed || !m.isAssistant(row) {
		return rows
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return h.assistant.replyNotices.MarkPage(callCtx, m.cfg.ID, sid, rows, m.call, transcripttext.Caller(h.managerCaller(h.sessionOwner(m.cfg.ID, sid))))
}

// refreshSettledReplyProjection publishes only the changed item after the manager's missing-reply notice settles a
// placeholder. It runs only for an open subscriber and never sends or resumes a turn.
func (h *Hub) refreshSettledReplyProjection(sid string) {
	m, ok := h.assistantMachineForSession(sid)
	if !ok {
		return
	}
	key := [2]string{m.cfg.ID, sid}
	h.mu.Lock()
	subscribed := h.audienceLocked().subs[key] != nil
	h.mu.Unlock()
	if !subscribed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var raw json.RawMessage
	if err := m.call(ctx, "session.items", map[string]any{
		"session_id": sid, "turns": 1, "lazy_images": true,
	}, &raw); err != nil {
		return
	}
	owner := h.sessionOwner(m.cfg.ID, sid)
	out, ok := transcripttext.RefreshPage(ctx, m.cfg.ID, sid, raw, transcripttext.Caller(h.managerCaller(owner)))
	if !ok {
		return
	}
	m.onEvent("session.items", out)
}

// sessionItems serves lazy images only when requested.
func (h *Hub) sessionItems(w http.ResponseWriter, r *http.Request, m *Machine) {
	q, queryErr := url.ParseQuery(r.URL.RawQuery)
	if h.sessionNavigation(w, r, m, q, queryErr) {
		return
	}
	read := sessioncache.PlanItems(r.PathValue("sid"), q)
	params := read.Params
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	defer h.enterForegroundRead(m)()
	sid := r.PathValue("sid")
	key, session := m.cacheSession(sid)
	if read.UserInputs {
		index, err := sessioncache.ReadInputIndex(ctx, params, m.indexWarmUntil, m.call)
		if err != nil {
			callErr(w, r, err)
			return
		}
		if !read.CompleteIndex(index) {
			writeErr(w, http.StatusBadGateway, errors.New("incomplete user input index"))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		telemetry.ItemsRead(r.Context(), "user_inputs", h.sessionCache.ObserveIndexHistory(key, session, index.History).String())
		writeJSON(w, index)
		return
	}
	cacheQuery := read.Query
	res, cached := h.sessionCache.Answer(key, session, cacheQuery, !m.reachable())
	if !cached.Served() {
		// One remote read per page and read fence, shared by the requests asking for it meanwhile (sessioncache Read).
		var err error
		res, err = h.sessionCache.Read(ctx, key, session, cacheQuery, func(ctx context.Context) (sessioncache.Page, error) {
			return sessioncache.ReadItemsPage(ctx, params, m.indexWarmUntil, m.call)
		})
		if err != nil {
			callErr(w, r, err)
			return
		}
		var valid bool
		cached, valid = read.Remote(res, cached)
		if !valid {
			writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("chatexport.node_version"))
			return
		}
	}
	if note, hasNewer := read.Inline(res); note {
		h.noteInlineViewPage(m.cfg.ID, sid, res.Items(), res.History(), hasNewer)
	}
	latestPage := read.Latest()
	rows := res.Items()
	if latestPage {
		rows = h.markSettledReplyPlaceholders(r.Context(), m, r.PathValue("sid"), rows)
	}
	res.SetItems(h.formatHTTPItems(r, rows))
	// Allow binding a pending live Hub TTFT on latest-page / incremental reads while keeping historical pages read-only.
	allowBind := read.Bind(res, principalOf(r.Context()).facts().ReadOnly())
	h.ttft.Annotate(m.cfg.ID, sid, res.Items(), allowBind)
	read.Project(&res)
	telemetry.ItemsRead(r.Context(), cacheQuery.Kind(), cached.String())
	writeItemsJSON(w, res)
}

// Pass only potential cards from the trusted node response, before compatibility rewrites for the client.
func (h *Hub) noteInlineViewPage(machine, sid string, items []proto.Item, history string, hasNewer bool) {
	settled := transcript.SettledTurnMask(items)
	var cards []proto.Item
	settledCount := 0
	allSettledSoFar := true
	for i, it := range items {
		if it.ID == "" || it.Role != "assistant" || it.Kind != proto.KindText || (it.FullSize == 0 && !wire.HasAssistantView(it.Text)) {
			continue
		}
		text := it.Text
		if it.FullSize > 0 {
			text = "" // the manager must read and validate the complete item
		}
		cards = append(cards, proto.Item{
			ID: it.ID, Seq: it.Seq, Role: it.Role, Kind: it.Kind, Text: text, TS: it.TS, FullSize: it.FullSize, RetiredSegment: it.RetiredSegment,
		})
		if allSettledSoFar && settled[i] {
			settledCount++
		} else {
			allSettledSoFar = false
		}
	}
	if len(cards) > 0 {
		h.sessionCache.Hints().Send(h.asstOf(h.sessionOwner(machine, sid)).to(context.Background()), assistantwire.EventInlineViewPage, assistantwire.SessionItems{
			MachineID: machine, SessionID: sid, Items: cards, History: history, SettledCount: settledCount, HasNewer: hasNewer,
		}, h.notifyBusContext, h.logf) // never waits on the bus: a backed-up one held items reads for 11-15s (#53209)
	}
}

func readSessionItem(w http.ResponseWriter, r *http.Request, m *Machine, method string, strict bool, out any) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	params := map[string]any{"session_id": r.PathValue("sid"), "item_id": r.PathValue("iid")}
	if strict {
		params["strict_read"] = true
	}
	if err := m.call(ctx, method, params, out); err != nil {
		callErr(w, r, err)
		return false
	}
	return true
}

func (h *Hub) sessionItemFull(w http.ResponseWriter, r *http.Request, m *Machine) {
	defer h.enterForegroundRead(m)()
	strict := r.URL.Query().Get("strict") == "1"
	var full struct {
		proto.Item
		StrictRead      bool `json:"strict_read,omitempty"`
		SourceTextBytes *int `json:"source_text_bytes,omitempty"`
	}
	if !readSessionItem(w, r, m, "session.item", strict, &full) {
		return
	}
	if strict && !full.StrictRead {
		writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("chatexport.node_version"))
		return
	}
	it := full.Item
	if !strict && !principalOf(r.Context()).facts().ReadOnly() {
		// A client opened an item whole. Let the channels following its view see it too (fleet_follow.go).
		h.sessionCache.Hints().Send(h.asstOf(h.sessionOwner(m.cfg.ID, r.PathValue("sid"))).to(context.Background()), assistantwire.EventSessionItems,
			assistantwire.SessionItems{MachineID: m.cfg.ID, SessionID: r.PathValue("sid"), Items: []proto.Item{it}}, h.notifyBusContext, h.logf)
	}
	if it.RuntimePlaceholder && transcript.ReplyPlaceholder(it.Text) {
		if row, listed := m.session(r.PathValue("sid")); listed && m.isAssistant(row) {
			owner := h.sessionOwner(m.cfg.ID, r.PathValue("sid"))
			callCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			it = transcripttext.MarkItem(callCtx, m.cfg.ID, r.PathValue("sid"), it, m.call,
				transcripttext.Caller(h.managerCaller(owner)))
		}
	}
	// MarkItem reads the node's unlocalized page. Run the client projection once over the final item so a settled
	// Chinese notice is translated and compatibility rewriting still applies.
	full.Item = h.formatHTTPItems(r, []proto.Item{it})[0]
	writeItemsJSON(w, full)
}

// sessionImage serves an item's original or its explicitly requested preview as raw bytes.
func (h *Hub) sessionImage(w http.ResponseWriter, r *http.Request, m *Machine) {
	defer h.enterForegroundRead(m)()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	query := r.URL.Query()
	sid, iid := r.PathValue("sid"), r.PathValue("iid")
	params, preview, err := sessioncache.SessionImageParams(sid, iid, query)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	key, session := m.cacheSession(sid)
	img, err := h.sessionCache.ReadImage(ctx, key, session, iid, preview, func(callCtx context.Context) (proto.Image, error) {
		var got proto.Image
		return got, m.call(callCtx, "session.image", params, &got)
	})
	if err != nil {
		callErr(w, r, err)
		return
	}
	if preview != 0 && (img.Preview != preview || img.Version == "") {
		// An older peer ignored the preview request. Keep the original on its own URL.
		query.Del("preview")
		query.Del("v")
		w.Header().Set("Cache-Control", "private, no-store")
		u := *r.URL
		if signedURLOf(r.Context()) {
			query.Del(urlSignParam)
			u.RawQuery = query.Encode()
			signed, _, signErr := h.signURLForPrincipal(principalOf(ctx), requestClientOf(ctx), u.RequestURI(), time.Now().UTC())
			if signErr != nil {
				writeErr(w, http.StatusForbidden, signErr)
				return
			}
			http.Redirect(w, r, signed, http.StatusFound)
			return
		}
		u.RawQuery = query.Encode()
		http.Redirect(w, r, u.RequestURI(), http.StatusFound)
		return
	}
	data, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var contentType string
	cache := "private, max-age=31536000, immutable"
	var tag string
	if preview != 0 {
		var ok bool
		if contentType, ok = servemime.Thumb(img.Mime); !ok {
			writeErr(w, http.StatusBadGateway, errors.New("invalid image preview"))
			return
		}
		tag = fmt.Sprintf("%q", fmt.Sprintf("preview-%d-%s-%s", preview, img.Version, contentType))
		if query.Get("v") != img.Version {
			cache = "private, no-cache"
		}
	} else {
		contentType = servemime.SessionImage(img.Mime)
		if contentType == "image/svg+xml" {
			// Preserve inline <style> rendering inside <img> while forcing top-level navigation to download
			// (preventing zero-JS meta-refresh/referrer exfiltration of ?token= URLs).
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
			w.Header().Set("Content-Disposition", "attachment")
		} else if contentType == "application/octet-stream" {
			w.Header().Set("Content-Disposition", "attachment")
		}
		tag = fmt.Sprintf("%q", fmt.Sprintf("original-%s-%s", contentType, img.ContentVersion()))
	}
	if signedURLOf(r.Context()) {
		cache = signedNoStoreHeader
	}
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("ETag", tag)
	if lists.TagMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(data)
}

func (h *Hub) sessionVisualization(w http.ResponseWriter, r *http.Request, m *Machine) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var html string
	if !readSessionItem(w, r, m, "session.visualization", false, &html) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment")
	vizCache := "private, max-age=31536000, immutable"
	if signedURLOf(r.Context()) {
		vizCache = signedNoStoreHeader
	}
	w.Header().Set("Cache-Control", vizCache)
	_, _ = w.Write([]byte(html))
}

// proxyBody forwards a POST body (plus session_id from the path) to the node.
func (h *Hub) proxyBody(method string) http.HandlerFunc {
	// Resuming an offline session can take a while (shell + claude startup).
	return h.proxyBodyFor(method, 90*time.Second)
}

// proxyBodyFor is proxyBody that waits up to timeout for the node.
func (h *Hub) proxyBodyFor(method string, timeout time.Duration, mutate ...func(*http.Request, map[string]any)) http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		p, ok := optionalObject(w, r, 32<<20)
		if !ok {
			return
		}
		p["session_id"] = r.PathValue("sid")
		for _, f := range mutate {
			f(r, p)
		}
		out, ok := h.callNode(w, r, m, method, p, timeout, "", nil)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	})
}

// interruptSession also retires pending follow-ups through the manager; this is the apps' Stop, so the node may answer first.
func (h *Hub) interruptSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	sid, received := r.PathValue("sid"), time.Now().UTC()
	p, ok := optionalObject(w, r, 32<<20)
	if !ok {
		return
	}
	clientop.InterruptParams(p, sid, received)
	r = h.captureHumanSubmission(r, "")
	out, ok := h.callNode(w, r, m, "session.interrupt", p, 90*time.Second, "", nil)
	if !ok {
		return
	}
	if _, ok := m.session(sid); ok {
		h.asstOf(h.sessionOwner(m.cfg.ID, sid)).UserStopped(r.Context(), assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: sid})
	}
	writeRawJSON(w, out)
}

func (h *Hub) listSessions(w http.ResponseWriter, r *http.Request) {
	named, ok := h.sessionsManager(w, r) // ?manager=<id>: that manager's computers only (sessions_list.go)
	if !ok {
		return
	}
	plan, err := sessioncache.PlanList(r.URL.Query())
	if err != nil {
		sessionListErr(w, err)
		return
	}
	switch {
	case plan.History():
		h.historySessions(w, r, named)
		return
	case plan.Paged():
		h.pagedSessions(w, r, named)
		return
	}
	mid, em, p, told := r.URL.Query().Get("machine_id"), extensionManager(r), principalOf(r.Context()), h.toldTo(r)
	if !sessioncache.LegacyAllowed(mid, em, h.reg().MachineOwner) {
		writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		return
	}
	scope := sessioncache.NewLegacyListScope(named, mid, em, p.Extension, h.requestLang(r), p.Role, h.sessionAccess().HideSpaces(r), told != nil)
	var stack [8]sessioncache.LegacyMachineInput
	inputs := stack[:0]
	for _, m := range h.reg().MachinesNow() {
		if owner := h.reg().MachineOwner(m.cfg.ID); scope.Includes(m.cfg.ID, owner) {
			inputs = append(inputs, h.deletions().For(m.cfg.ID).LegacyInput(m.cfg.ID, owner, m.keptSessions(), told.Of(m.cfg.ID)))
		}
	}
	h.listCache.Legacy().Serve(w, r, scope, inputs, gzipWanted(r))
}

func (h *Hub) startSession(w http.ResponseWriter, r *http.Request) {
	var input startplan.Request
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, proto.MessageBodyLimit)) // a first message with its pictures
	if err == nil {
		err = json.Unmarshal(body, &input)
	}
	if err != nil {
		writeBodyErr(w, err, err)
		return
	}
	var via any
	_ = json.Unmarshal(input.Via, &via)
	input.Via = nil
	h.startSessionWith(w, r, input, false, viaMarked(via))
}

// Neither a generated handoff nor an indirect request counts as the owner's input.
func (h *Hub) startSessionWith(w http.ResponseWriter, r *http.Request, p startplan.Request, handoff, indirect bool) {
	replay := heldStartReplayOf(r.Context())
	var replayID *string
	if replay != nil {
		replayID = &replay.opID
	}
	pr := principalOf(r.Context())
	var plan startplan.Admission[Machine]
	defer plan.Reservation.Release(h.releaseExecutionPoolSlot)
	if !plan.Prepare(w, r, p, pr.facts(), handoff, replayID, h.captureHumanSubmission) {
		return
	}
	r = plan.HTTP
	if !plan.Select(w, startplan.Pool{
		Owner: func(w http.ResponseWriter, r *http.Request) (string, bool) { return h.owner(w, r, h.byRequest) }, Reserve: h.reserveExecutionPool, CallError: callErr,
		Wait: h.waitManagerOf, Offers: h.managerCan, Offline: func(w http.ResponseWriter) { callErrNoRequest(w, errManagerOffline) },
	}, startplan.Target[Machine]{
		Owner: h.sessionOwner, Own: h.managerSelector().Own, Machine: h.reg().MachineByID, ID: func(m *Machine) string { return m.cfg.ID },
		Cwd: startCwd, Revoked: h.machineAccess().RevokedID, Untrusted: h.trust.Untrusted, Announces: (*Machine).announces,
		Modes: h.modeAccess(), Sessions: h.privateSessions(),
	}) {
		return
	}
	p, orig, m, owner := plan.Request, plan.Original, plan.Machine, plan.Owner
	hasLinks, hasSubagent, firstInput := plan.Links, plan.Subagent, plan.FirstInput
	indirect = indirect || hasSubagent
	opID, canHold := plan.Hold(replayID, handoff, personSent, h.requestWants)
	if canHold && !m.isConnected() && h.tryHoldStart(r.Context(), w, r, m, orig, opID, true) {
		return
	}
	requestedAgent := cmp.Or(p.AgentType, configuredAgent(m, p.Launcher))
	p.TabName = strings.TrimSpace(p.TabName)
	nameFrom := p.Prompt
	if strings.TrimSpace(p.NameHint) != "" {
		nameFrom = p.NameHint
	}
	async := assistantwire.CanStartAsync(p.Async, p.ResumeSessionID, p.Launcher, requestedAgent)
	parent := r.Context()
	detached := r.Header.Get("X-Persona-Op-Id") != ""
	if detached {
		// Finish an accepted start even if its HTTP response is lost; client_ops records the outcome.
		parent = context.WithoutCancel(parent)
	}
	startErr := func(err error) {
		if detached {
			// The start ran on without its caller, and this answer is the receipt a retry with the same op id gets
			// back: it says what became of the start, never callErr's 499 for a caller that left (#19729).
			callErrNoRequest(w, err)
			return
		}
		callErr(w, r, err)
	}
	startedAt := time.Now()
	ctx, cancel := context.WithDeadline(parent, startedAt.Add(startBudgetForLauncher(async && !p.WorkSession, p.Launcher)))
	defer cancel()
	var res struct {
		Session      proto.Session `json:"session"`
		LauncherNote string        `json:"launcher_note,omitempty"` // a default it lacks gave way to another (#4661)
		// Instead: what an engine that runs only its own launchers ran in place of what was asked (#8140, the node's
		// answer passed on); launcher_note says it.
		Instead *proto.StartInstead `json:"instead,omitempty"`
		// LinksError reports a link failure after a successful start.
		LinksError string `json:"links_error,omitempty"`
	}
	raw, _ := json.Marshal(p)
	params := map[string]any{}
	_ = json.Unmarshal(raw, &params)
	// Strip Hub/Manager-only pool, link, origin, and visitor fields before forwarding session.start to the node.
	for _, key := range [...]string{"pool", "allowed_machines", "machine_dirs", "sticky_machine", "parent", "links", "origin", "purpose", "visitor"} {
		delete(params, key)
	}
	name := "" // a local placeholder now; the manager names the returned session in the background
	if p.TabName == "" && p.ResumeSessionID == "" && p.Launcher != claudeDesktopLauncher {
		name = nameFrom // Claude's desktop app has no tab: its manager names the session once the start has ended
	}
	// Resolve the agent parameters with the time remaining since the original start.
	if plan.RequireLauncher {
		params["require_launcher"] = true
	}
	start := assistantwire.StartKey(randomHex(8)) // this start, to its manager: from its params to its end and to-do link
	note, results, err := h.agentStartParams(ctx, owner, m, p, params, name, start)
	delete(params, "tier")
	delete(params, "capability")
	cancel()
	if err != nil {
		var refused *startplan.Refused
		if errors.As(err, &refused) {
			writeErr(w, 400, err)
			return
		}
		startErr(err) // 503 assistant_offline without the manager (the machine is its to reach), else 502
		return
	}
	resolvedLauncher, _ := params["launcher"].(string)
	resolvedAgent, _ := params["agent_type"].(string)
	if !plan.CheckResolved(w, params, resolvedLauncher, resolvedAgent, m.name) {
		return
	}
	if resolvedAgent == "" && p.ResumeSessionID != "" {
		if c, ok := m.session(p.ResumeSessionID); ok {
			resolvedAgent = c.Agent
		}
	}
	if p.TodoID != "" {
		// The manager owns the handoff decision and any images it adds to the first input.
		hand := assistantwire.TodoHandoff{TodoID: p.TodoID, Text: p.Prompt, Agent: resolvedAgent}
		if p.ResumeSessionID == "" {
			hand.New, hand.MachineID, hand.Cwd = true, m.cfg.ID, startCwd(m, p.Cwd)
		}
		decided, handoffImages, ok := h.todoHandoff(r.Context(), w, hand)
		if !ok {
			return
		}
		p.Prompt = decided
		params["prompt"] = decided
		if strings.TrimSpace(decided) != "" {
			p.Images = append(p.Images, handoffImages...)
			mergeTodoImages(params, handoffImages)
		}
	}
	if !plan.CheckHandoff(w, params, resolvedLauncher, handoff) {
		return
	}
	async, _ = params["async"].(bool)
	ctx, cancel = context.WithDeadline(parent, startedAt.Add(startBudgetForLauncher(async && !p.WorkSession, resolvedLauncher)))
	defer cancel()
	method, allowed := plan.NodeRequest(w, params, h.privateSessions(), setWorkLauncherConfig)
	if !allowed {
		return
	}
	if p.ResumeSessionID == "" && opID != "" {
		params["op_id"] = opID // nodeproto.StartOpID: recorded by the node for reconnect reconciliation (#10674)
	}
	if h.reg().MachineOwner(m.cfg.ID) != owner {
		startErr(errManagerOffline)
		return
	}
	err = m.call(ctx, method, params, &res)
	model, _ := params["model"].(string)
	report := assistantwire.StartEnded{MachineID: m.cfg.ID, SessionID: p.ResumeSessionID, Launcher: resolvedLauncher, OK: err == nil, Start: start}
	if results != nil {
		report.Result = &assistantwire.AgentStartResult{
			ID: assistantwire.AgentStartResultID(randomHex(16)), SessionID: wireids.SessionID(res.Session.SessionID), Starting: res.Session.Starting, PickedModel: p.Model, PlannedModel: model, Launcher: res.Session.Launcher, Model: res.Session.Model, Instead: res.Instead,
		}
	}
	if replay != nil {
		replay.nodeCalled, replay.nodeErr = true, err
	}
	if err != nil {
		err = startplan.DirectoryRefusal(err, startCwd(m, p.Cwd))
		if canHold && errors.Is(err, errOffline) && h.tryHoldStart(ctx, w, r, m, orig, opID, false) {
			return
		}
		h.startEnded(owner, results, report, err)
		if plan.ResumeHidden(err) {
			// Use the same hidden-session error when the node rejects the guarded resume.
			writeErr(w, http.StatusNotFound, sessioncache.ErrDeleteUnknown)
			return
		}
		startErr(apierr.OnMachine(err, m.name())) // a launcher the new tab cannot run "on <name>'s MacBook"
		return
	}
	if !async && p.ResumeSessionID == "" && res.Session.SessionID != "" && res.Session.SourceKind == proto.SourceClaudeDesktop {
		report.Started = &assistantwire.StartedSession{SessionID: assistantwire.AgentSessionID(res.Session.SessionID),
			Title: res.Session.Title, NameFrom: startplan.CutNameFrom(nameFrom)}
	}
	// Legacy managers expect the Hub to supply the final launcher and to
	// report a model separately, once the session is actually running.
	if results == nil && res.Instead != nil && res.Instead.Launcher != "" && res.Session.Launcher != "" {
		report.Launcher = res.Session.Launcher
	}
	if results != nil || !async {
		h.startEnded(owner, results, report, nil)
	}
	recordFirstInput := func() {
		// Before the machine lists it, the returned session says where it runs.
		started := res.Session
		started.Cwd = cmp.Or(started.Cwd, startCwd(m, p.Cwd))
		h.recordAcceptedProjectReviewInput(ctx, r, m.cfg.ID, started.SessionID, "first-agent:"+started.SessionID, &started, indirect)
	}
	if firstInput && p.TodoID == "" {
		// Record accepted input before the listing wait can be interrupted.
		recordFirstInput()
	}
	if results == nil && p.Model != "" && p.ResumeSessionID == "" && model == strings.TrimSpace(p.Model) &&
		(res.Instead == nil || res.Instead.Model == "") {
		if async {
			go h.modelUsedOnceStarted(owner, m.cfg.ID, res.Session.SessionID, report.Launcher, model)
		} else {
			h.modelUsed(owner, m.cfg.ID, report.Launcher, model)
		}
	}
	res.Session.MachineID = m.cfg.ID
	res.Session.Origin, res.Session.OriginRef, res.Session.OpenedBy = "", "", ""
	if extRole := pr.facts().ExternalRole(); res.Session.SessionID != "" && extRole != "" {
		recCtx, recCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		recRes, recErr := callAssistant(recCtx, h.asstOf(owner), assistantwire.AgentExternalOriginMethod, assistantwire.AgentExternalOriginParams{
			MachineID: wireids.MachineID(m.cfg.ID), SessionID: wireids.SessionID(res.Session.SessionID), Role: extRole, Extension: wireids.ExtensionID(pr.Extension), Origin: plan.Origin, OriginRef: plan.OriginRef, Create: p.ResumeSessionID == "", Resume: p.ResumeSessionID != "",
		})
		recCancel()
		if recErr != nil {
			h.logf("startSession: record external agent origin (%s/%s) for %s/%s: %v", pr.Role, pr.Extension, m.cfg.ID, res.Session.SessionID, recErr)
		} else {
			res.Session.Origin, res.Session.OriginRef, res.Session.OpenedBy = recRes.Origin, recRes.OriginRef, recRes.OpenedBy
		}
	}
	if hasSubagent && res.Session.SessionID != "" && res.Session.Status != proto.StatusBlocked {
		res.Session.IsSubagent = true
		if res.Session.ParentSessionID == "" && p.ParentSessionID != "" {
			res.Session.ParentSessionID = p.ParentSessionID
		}
		parentMachine := p.ParentMachineID
		if parentMachine == m.cfg.ID {
			parentMachine = ""
		}
		res.Session.SetSubagentProvenance(
			cmp.Or(res.Session.ParentMachineID(), parentMachine), res.Session.A2ATaskID(), cmp.Or(res.Session.SubagentOrigin(), p.SubagentOrigin),
		)
	}
	if hasLinks && res.Session.SessionID != "" {
		allLinks := make([]proto.EntityLinkInput, 0, len(p.Links)+1)
		if strings.TrimSpace(string(p.Parent)) != "" {
			allLinks = append(allLinks, proto.EntityLinkInput{
				Peer:      p.Parent,
				Direction: proto.EntityLinkFrom,
				Relation:  proto.EntityLinkParent,
			})
		}
		allLinks = append(allLinks, p.Links...)
		if err := h.attachSessionLinks(parent, owner, m.cfg.ID, res.Session.SessionID, allLinks); err != nil {
			res.LinksError = err.Error()
		}
	}
	namingSession := res.Session
	listed := false
	if shown, ok := h.awaitListed(ctx, m, res.Session.SessionID); ok {
		res.Session.State = shown.State // as the manager works it out (fleet_link.go)
		namingSession = shown
		listed = true
	}
	if p.TodoID != "" && p.ResumeSessionID == "" && strings.TrimSpace(p.Prompt) == "" && len(p.Images) == 0 {
		cwd := res.Session.Cwd
		if cwd == "" {
			cwd = startCwd(m, p.Cwd)
		}
		h.fresh.add(m.cfg.ID, res.Session.SessionID, p.TodoID, cwd) // its first message gets the background
	}
	if p.TodoID != "" {
		// The manager links it (a session without a title is named from its prompt) and says the todo's title.
		linked, err := h.asst().TodoLink(ctx, assistantwire.TodoLinkParams{TodoID: p.TodoID, MachineID: m.cfg.ID,
			SessionID: res.Session.SessionID, Title: res.Session.Title, Cwd: res.Session.Cwd, Agent: res.Session.Agent, Prompt: nameFrom,
			Started: p.ResumeSessionID == "", Start: start}) // a new session has no turn before its link (#34163)
		if err != nil {
			h.logf("startSession: link todo %s for %s/%s failed: %v", p.TodoID, m.cfg.ID, res.Session.SessionID, err)
		} else {
			res.Session.Todo = &proto.TodoRef{ID: p.TodoID, Title: linked.Title}
		}
		if firstInput {
			// After the link, so the manager finds the task when the relay delivers it.
			recordFirstInput()
		}
	}
	if firstInput && !handoff && !hasSubagent && replay == nil && personSent(r.Context()) && res.Session.SessionID != "" {
		// A first message that goes in with the start is the owner speaking, as one sent after the start is (send.go):
		// the manager takes it as the owner's activity in the session (last_user_msg_at among it, which keeps it in
		// Agents Highlights). Only a start the owner makes now: a held start played again when its computer is back may
		// come hours later, while they are away. The assistant's own starts come as device calls and never pass here.
		h.asstOf(h.sessionOwner(m.cfg.ID, res.Session.SessionID)).userSpoke(context.WithoutCancel(r.Context()),
			assistantwire.UserSpokeParams{
				SessionRef: assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: res.Session.SessionID},
				At:         time.Now().UTC(),
				Sender:     assistantwire.UserSpokeSenderPerson,
			})
	}
	plan.Reservation.Started(m.cfg.ID, res.Session, async, listed, namingSession.Starting, h.releaseExecutionPoolSlot, h.releasePoolSlotOnceSettled)
	m.mu.Lock()
	engine := proto.EngineNames[cmp.Or(p.Host, startEngine(m.info))]
	m.mu.Unlock()
	res.LauncherNote = apierr.JoinNotes(h.requestLang(r), note, apierr.StartInstead(h.requestLang(r), engine, m.name(), res.Instead, res.Session))
	if !listed && res.Session.SessionID != "" {
		h.rememberRecentStart(m.cfg.ID, owner, res.Session)
	}
	res.Session = h.toldTo(r).Row(m.cfg.ID, res.Session)
	writeJSON(w, res)
	if p.TabName == "" && p.ResumeSessionID == "" && !desktopStartLauncher(resolvedLauncher) {
		requested, _ := params["tab_name"].(string)
		_ = h.notifyBus(h.reg().MachineOwner(m.cfg.ID), assistantwire.EventAgentTabNameStarted, assistantwire.AgentTabNameStart{
			MachineID: assistantwire.AgentMachineID(m.cfg.ID), SessionID: assistantwire.AgentSessionID(res.Session.SessionID),
			TabID:           assistantwire.AgentTabID(cmp.Or(namingSession.SlotID, namingSession.TabID)),
			ExpectedTabName: cmp.Or(namingSession.RenamableTabName(), requested), NameFrom: nameFrom,
		})
	}
}

// A negotiated report belongs to the connection that supplied the plan.
func (h *Hub) startEnded(owner string, results *busConn, report assistantwire.StartEnded, err error) {
	if !clientop.StartReport(&report, err) {
		return
	}
	if results != nil {
		_ = results.peer.Notify(assistantwire.EventStartEnded, report)
		return
	}
	h.asstOf(owner).notify(assistantwire.EventStartEnded, report)
}

func startEngine(info proto.NodeInfo) string {
	return info.EngineDefault()
}

func configuredAgent(m *Machine, launcher string) string {
	for _, l := range m.cfg.Launchers {
		if l.Name == launcher {
			return l.AgentType
		}
	}
	return ""
}

func startBudget(async bool) time.Duration {
	if async {
		return 15 * time.Second
	}
	return nodeproto.DirectStartSeconds * time.Second
}

// claudeDesktopLauncher is the node's launcher that starts a session in Claude's desktop app (node/claudedesktop_new.go).
const claudeDesktopLauncher = "claude-desktop"

func desktopStartLauncher(launcher string) bool {
	return launcher == claudeDesktopLauncher || launcher == "codex-app"
}

func startBudgetForLauncher(async bool, launcher string) time.Duration {
	if desktopStartLauncher(launcher) {
		return 3 * time.Minute // seed (30s), import (15s), and first message (up to 2m)
	}
	return startBudget(async)
}

// ---- WebSocket ----

type client struct {
	canonicalContracts atomic.Bool
	cancel             context.CancelFunc
	done               <-chan struct{} // the phone connection ended; pending writes become uncertain
	stopping           atomic.Bool
	readOnlyRejected   atomic.Bool
	dropped            atomic.Bool // closed for falling behind (dropSlow): the close runs once, not once per send that finds it full

	hub            *Hub
	conn           *websocket.Conn
	frameMu        sync.Mutex // held for each data frame writeWS writes (rejectClientHello: client_admission.go)
	out            chan []byte
	terminal       *socketflow.TerminalQueue
	bootstrap      *socketBootstrap
	mu             sync.Mutex
	meter          *socketTraffic
	traffic        trafficAttribution   // inferred once from the upgrade; hello may refine platform
	indexedSubs    map[[2]string]uint64 // subscription generation under Hub.mu
	subs           map[[2]string]bool
	subWG          sessioncache.BacklogWorkers
	termSubs       map[[3]string]bool       // canonical machine, session, requested machine; independent of stream retries
	fsw            map[[3]string]fsWatchReq // {machine id, cwd, asked id} -> the folders this browser has open there (fswatch.go)
	phone          bool
	phoneID        string
	phoneToolNames map[string]bool
	phonePhysical  bool
	relay          *devicerelay.Connection
	activeAt       time.Time
	sim            bool // a simulator registered as phone: only used when no real iPhone is connected
	// runtimeCLI: the phone's DEBUG app offers its runtime CLI (runtime_cli.go); never one of the phone's tools.
	runtimeCLI bool
	// desktop: a desktop app (the Mac app, register_desktop); never the phone (desktops.go).
	desktop bool
	// device, role and kind: whose credential opened the connection (devicetokens.go); device is empty for the pairing token.
	device, role, kind string
	scopes             []string
	expiresAt          time.Time
	uiConnection       string // hub-owned identity for targeted extension page transport
	terminalCommands   terminalQueue
	endingViews        map[string]chan struct{} // under Hub.fulls.mu until the end frame enters out
	fullViews          map[string]*fullRelay    // under Hub.fulls.mu
	uiWork             sync.WaitGroup
	uiRequests         chan struct{}
	uiRoute            chan uiStreamRequest // one dispatcher per app reader
	uiManagers         map[string]bool
	extTerm            *extterminal.Conn // the extension terminals it opened (hub/extterminal)
	extSocket          extsocket.State   // the extension socket projection state (hub/extterminal/extsocket)
	// pushDevice links the app registration to its paired credential.
	pushDevice string
	// delta clients retain the per-machine rows they last saw.
	delta    bool
	listMode bool // sessions_list: HTTP pages plus lightweight invalidations, never a full snapshot
	have     map[string]map[string][]byte
	// urlFeatures: what the app listed in the WebSocket URL's ?features= (wants).
	urlFeatures map[string]bool
	// clean: the app closed the connection itself (gone to the background), rather than the network dropping it.
	clean           bool
	lazy            bool // asked for items without image data (subscribe with lazy_images)
	fold            bool // asked for backlogs with the agent's work folded (subscribe with fold_work)
	name            string
	since           time.Time
	meta            clientMeta            // what it said about itself in client_hello (clientmeta.go)
	told            taskcaps.ToldFeatures // of the features: its hello, then pushFeatures
	acceptLang      i18n.Lang             // its upgrade request's Accept-Language (locale.go)
	deviceSessionID int64                 // immutable after registration in Hub.clients
}

// sendJSON queues a frame without blocking on slow clients.
func (c *client) sendJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.queue(b)
}

func (h *Hub) broadcast(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var typ string
	var ix proto.Interaction
	var carries bool
	switch e := v.(type) {
	case proto.ConversationDeletedEvent:
		key := [2]string{string(e.MachineID), string(e.SessionID)}
		h.mu.Lock()
		if group := h.bus.audience.subs[key]; group != nil {
			for c := range group.clients {
				h.bus.audience.unsubscribe(c, key)
			}
		}
		h.mu.Unlock()
		typ = string(e.HubEventType())
	case proto.HubEvent:
		typ = string(e.HubEventType())
		if withCard, ok := e.(interface{ HubEventInteraction() proto.Interaction }); ok {
			ix, carries = withCard.HubEventInteraction(), true
		}
	case map[string]any:
		typ, _ = e["type"].(string)
		ix, carries = e["interaction"].(proto.Interaction)
	}
	var elicitation, approvalMirror bool
	if carries {
		elicitation = ix.Kind == proto.IxElicitation
		approvalMirror = ix.MirrorOf != ""
		h.leaveToOrca(ix)
	}
	h.broadcastToApprovalMirror(typ, b, elicitation, approvalMirror)
}

// broadcastRaw sends every app the message b (of type typ).
func (h *Hub) broadcastRaw(typ string, b []byte) { h.broadcastToApprovalMirror(typ, b, false, false) }

func (h *Hub) broadcastToApprovalMirror(typ string, b []byte, elicitation, approvalMirror bool) {
	switch typ {
	case string(proto.HubUpdateEventType):
		var envelope updateBroadcastEnvelope
		if json.Unmarshal(b, &envelope) != nil {
			return
		}
		var err error
		b, err = redactUpdateEnvelope(envelope, h.userLang())
		if err != nil {
			return
		}
	case "sessions", "interaction", "interaction_resolved": // what the Fleet activity is made of
		h.live.changed()
	}
	// Hold broadcast order through fan-out and select recipients atomically with replay registration.
	h.bus.audience.broadcast.Lock()
	defer h.bus.audience.broadcast.Unlock()
	h.mu.Lock()
	b, accepted := h.replay.Append(typ, b, elicitation, approvalMirror, time.Now(), randomHex)
	if !accepted {
		h.mu.Unlock()
		return
	}
	targets := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	localize := i18n.ExtensionEvent
	if typ == "machines" {
		localize = localizedMachineEvent
	}
	forms, legacy := map[i18n.Lang][]byte{}, map[i18n.Lang][]byte{}
	for _, c := range targets {
		c.mu.Lock()
		features := c.meta.features
		if httpauth.Socket(c.role).Broadcast(typ) && (!elicitation || features["elicitation"]) &&
			(!approvalMirror || features[featureApprovalMirrors] || c.urlFeatures[featureApprovalMirrors]) &&
			(typ != legacyLarkEvent || !features[featureLarkViaMessaging]) {
			l := c.frameLangLocked()
			frame := localizedOnce(forms, l, b, localize)
			if !c.canonical() {
				if legacy[l] == nil {
					legacy[l] = compat.ProjectJSON(frame, false)
				}
				frame = legacy[l]
			}
			c.queueProjected(frame)
		}
		c.mu.Unlock()
	}
}

// Resolve the language under the same metadata lock as projection and queue admission.
func (c *client) frameLangLocked() i18n.Lang {
	if l := i18n.Lang(c.meta.Locale); i18n.Valid(l) {
		return l
	}
	if i18n.Valid(c.acceptLang) {
		return c.acceptLang
	}
	if c.hub != nil {
		return c.hub.userLang()
	}
	return i18n.Default
}

const legacyLarkEvent = "lark"

// featureLarkViaMessaging suppresses duplicate legacy notices after client negotiation.
const featureLarkViaMessaging = "lark_via_messaging"

// Hub.mu guards the indexes. The client's subscription map owns tombstones.
type socketAudience struct {
	broadcast  sync.Mutex
	subs       map[[2]string]*sessionSubscribers
	ui         map[string]*client
	known      int
	nextSub    uint64
	nextScreen atomic.Uint64
}

type sessionSubscribers struct {
	order      sync.Mutex // batches for this session are encoded and queued in order
	clients    map[*client]struct{}
	lastScreen uint64 // last screen admitted under order
}

// lockSubscribers returns with session order and Hub.mu held for the same index generation.
func (h *Hub) lockSubscribers(key [2]string) *sessionSubscribers {
	h.mu.Lock()
	for {
		g := h.audienceLocked().subs[key]
		if g == nil {
			h.mu.Unlock()
			return nil
		}
		if g.order.TryLock() {
			return g
		}
		h.mu.Unlock()
		g.order.Lock()
		h.mu.Lock()
		if h.bus.audience.subs[key] == g {
			return g
		}
		g.order.Unlock()
	}
}

func (a *socketAudience) subscribe(c *client, key [2]string) {
	if a.subs[key] == nil {
		a.subs[key] = &sessionSubscribers{clients: make(map[*client]struct{})}
	}
	a.subs[key].clients[c] = struct{}{}
	if c.indexedSubs[key] == 0 {
		a.nextSub++
		putEntry(&c.indexedSubs, key, a.nextSub)
	}
}

func (a *socketAudience) unsubscribe(c *client, key [2]string) {
	delete(c.indexedSubs, key)
	g := a.subs[key]
	if g == nil {
		return
	}
	delete(g.clients, c)
	if len(g.clients) == 0 {
		delete(a.subs, key)
	}
}

func (a *socketAudience) add(c *client) {
	if c.uiConnection != "" {
		a.ui[c.uiConnection] = c
	}
	c.mu.Lock()
	for k := range c.subs {
		a.subscribe(c, k)
	}
	c.mu.Unlock()
	a.known++
}

func (h *Hub) audienceLocked() *socketAudience {
	a := &h.bus.audience
	if a.subs == nil {
		a.subs = make(map[[2]string]*sessionSubscribers)
		a.ui = make(map[string]*client)
	}
	if a.known != len(h.clients) {
		// Reconcile direct registry changes without replacing an in-flight
		// publisher's session-order lock for a continuing subscriber.
		for key, group := range a.subs {
			for c := range group.clients {
				c.mu.Lock()
				_, live := h.clients[c]
				if !live || !c.subs[key] {
					a.unsubscribe(c, key)
				}
				c.mu.Unlock()
			}
		}
		clear(a.ui)
		a.known = 0
		for c := range h.clients {
			a.add(c)
		}
	}
	return a
}

func (h *Hub) forgetAudienceLocked(c *client) {
	a := &h.bus.audience
	for k := range c.indexedSubs {
		a.unsubscribe(c, k)
	}
	if a.ui[c.uiConnection] == c {
		delete(a.ui, c.uiConnection)
	}
	a.known = len(h.clients)
}

func (h *Hub) toSubscribers(machineID, sessionID string, v any) {
	h.toSubscribersWith(machineID, sessionID, "", v)
}

// toSubscribersWith builds a frame only when a subscribed client wants the feature.
func (h *Hub) toSubscribersWith(machineID, sessionID, feature string, v any) {
	if h.conversationDeleted(machineID, sessionID) {
		return
	}
	key := [2]string{machineID, sessionID}
	var screen uint64
	if _, ok := v.(screenPush); ok {
		screen = h.bus.audience.nextScreen.Add(1)
	}
	g := h.lockSubscribers(key)
	if g == nil {
		return
	}
	defer g.order.Unlock()
	// A blocked publisher can retry on a replacement watch whose first
	// screen has already arrived. Keep that watch's most recent screen.
	if screen != 0 && screen < g.lastScreen {
		h.mu.Unlock()
		return
	}
	type recipient struct {
		client     *client
		generation uint64
	}
	var first [1]recipient
	targets := first[:0]
	needsLegacy := false
	for c := range g.clients {
		if h.subscribedLocked(c, key, feature) {
			legacy := !c.canonical()
			targets = append(targets, recipient{c, c.indexedSubs[key]})
			needsLegacy = needsLegacy || legacy
		}
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var projected []byte
	if needsLegacy {
		projected = compat.ProjectJSON(b, false)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// The node remembers a delta before publishing it. A disconnect may have
	// cleared that text even before this publisher obtained the session lock.
	if d, ok := v.(deltaPush); ok && h.deltas != nil && (d.Text != h.deltas[key] || d.ItemID != h.deltaItems[key]) {
		return
	}
	for _, to := range targets {
		c := to.client
		if c.indexedSubs[key] != to.generation {
			continue
		}
		c.mu.Lock()
		if _, live := h.clients[c]; live && c.subs[key] && (feature == "" || c.urlFeatures[feature] || c.meta.features[feature]) {
			frame := b
			if !c.canonical() {
				if projected == nil {
					projected = compat.ProjectJSON(b, false)
				}
				frame = projected
			}
			if c.queueProjected(frame) && screen != 0 {
				g.lastScreen = screen
			}
		}
		c.mu.Unlock()
	}
}

func (h *Hub) subscribedLocked(c *client, key [2]string, feature string) bool {
	c.mu.Lock()
	sub := c.subs[key]
	c.mu.Unlock()
	if !sub {
		h.bus.audience.unsubscribe(c, key)
		return false
	}
	_, live := h.clients[c]
	return live && (feature == "" || c.wants(feature))
}

// Retained-state publication and replay must share a critical section.
func (h *Hub) toSubscribersLocked(machineID, sessionID, feature string, v any) {
	key := [2]string{machineID, sessionID}
	g := h.audienceLocked().subs[key]
	if g == nil {
		return
	}
	var b, legacy []byte
	for c := range g.clients {
		if !h.subscribedLocked(c, key, feature) {
			continue
		}
		if b == nil {
			var err error
			b, err = json.Marshal(v)
			if err != nil {
				return
			}
		}
		frame := b
		if !c.canonical() {
			if legacy == nil {
				legacy = compat.ProjectJSON(b, false)
			}
			frame = legacy
		}
		c.queueProjected(frame)
	}
}

// Sorted fields preserve legacy frame bytes without map allocation.
type (
	deltaPush struct {
		ItemID    string `json:"item_id,omitempty"`
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		Type      string `json:"type"` // "delta"
	}
	screenPush struct {
		MachineID string    `json:"machine_id"`
		SessionID string    `json:"session_id"`
		Status    string    `json:"status"`
		Text      string    `json:"text"`
		TS        time.Time `json:"ts"`
		Type      string    `json:"type"` // "screen"
	}
	livePush struct {
		Live      *proto.SessionLive `json:"live"`
		MachineID string             `json:"machine_id"`
		SessionID string             `json:"session_id"`
		Type      string             `json:"type"` // "live"
	}
)

// itemsToSubscribers builds each language and feature variant once per batch.
func (h *Hub) itemsToSubscribers(machineID, sessionID string, items []proto.Item, span itemSpan, moreAfter, batchMore bool) {
	if h.conversationDeleted(machineID, sessionID) {
		return
	}
	if items == nil {
		items = []proto.Item{}
	}
	loggedDowngrade := false
	buildFrames := func(items []proto.Item) [][]byte {
		frames, downgraded, _ := marshalItemsFramesWithLimits(itemsFrameOpts{
			machineID: machineID,
			sessionID: sessionID,
			items:     items,
			span:      span,
			moreAfter: moreAfter,
			batchMore: batchMore,
		}, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
		if downgraded && !loggedDowngrade && h.logger != nil {
			loggedDowngrade = true
			to := 0
			if span.ToSeq != nil {
				to = *span.ToSeq
			}
			h.logf("warn: downgraded oversized rewrite items broadcast machine_id=%q session_id=%q items=%d to_seq=%d", machineID, sessionID, len(items), to)
		}
		return frames
	}
	// One message per language and image mode: the node's Chinese lines read in each connection's (transcript_text.go).
	type form struct {
		lang  i18n.Lang
		lazy  bool
		draws transcripttext.Draws
	}
	// Serialize item batches while their frames are built outside the registry lock.
	key := [2]string{machineID, sessionID}
	g := h.lockSubscribers(key)
	if g == nil {
		return
	}
	defer g.order.Unlock()
	type variant struct {
		form
		canonical bool
	}
	variantLocked := func(c *client) variant {
		draws := transcripttext.DrawsOf(c.meta.Platform, func(f string) bool { return c.meta.features[f] })
		return variant{form{lang: c.frameLangLocked(), lazy: c.lazy, draws: draws}, c.canonical()}
	}
	type target struct {
		client     *client
		generation uint64
		variant    variant
	}
	targets := make([]target, 0, len(g.clients))
	for c := range g.clients {
		c.mu.Lock()
		if c.subs[key] {
			targets = append(targets, target{c, c.indexedSubs[key], variantLocked(c)})
		} else {
			h.bus.audience.unsubscribe(c, key)
		}
		c.mu.Unlock()
	}
	h.mu.Unlock()
	msgs := make(map[form][][]byte)
	legacy := make(map[form][][]byte)
	framesFor := func(v variant) [][]byte {
		frames, ok := msgs[v.form]
		if !ok {
			its := transcripttext.ClientItems(v.lang, v.draws, transcripttext.Items(v.lang, items))
			if v.lazy {
				its = proto.WithoutImageData(its)
			}
			frames = buildFrames(its)
			msgs[v.form] = frames
		}
		if v.canonical {
			return frames
		}
		if _, ok := legacy[v.form]; !ok {
			projected := slices.Clone(frames)
			for i, b := range frames {
				projected[i] = compat.ProjectJSON(b, false)
			}
			legacy[v.form] = projected
		}
		return legacy[v.form]
	}
	for _, to := range targets {
		c, v := to.client, to.variant
		for {
			frames := framesFor(v)
			h.mu.Lock()
			c.mu.Lock()
			current := variantLocked(c)
			subscribed := c.subs[key] && c.indexedSubs[key] == to.generation
			if subscribed && current == v {
				for _, b := range frames {
					if !c.queueProjected(b) {
						break
					}
				}
			}
			c.mu.Unlock()
			h.mu.Unlock()
			if !subscribed || current == v {
				break
			}
			v = current
		}
	}
}

// phoneClient prefers the eligible primary device, then real devices by recent activity.
func (h *Hub) phoneClient(tool ...string) *client {
	name := ""
	if len(tool) > 0 {
		name = tool[0]
	}
	hints := h.phoneDeviceHints()
	h.mu.Lock()
	defer h.mu.Unlock()
	if primary, offers := h.primaryPhoneLocked(name, hints); offers {
		if c := h.phoneClientLocked(name, primary, hints); c != nil {
			return c
		}
	}
	return h.phoneClientLocked(name, "", hints)
}

func (h *Hub) socketUnavailableLocked(c *client) bool {
	return h.wsStopping || h.stopping.Load() || h.quiesce.switching.Load() || h.devtok.devices.Revoked(c.device) || httpauth.Socket(c.role).Disabled(c.kind, h.readOnlySessionsAllowed)
}

func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request) {
	if !h.enterWS() {
		http.Error(w, "hub stopping", http.StatusServiceUnavailable)
		return
	}
	defer h.wsHandlers.Done()
	upgrade := &wsUpgrade{ResponseWriter: w}
	// Independent deflate per message (RFC 7692) shrinks JSON broadcasts like sessions and task_plan
	// without keeping per-socket compression windows in memory; clients that do not advertise it fall back to plain frames.
	conn, err := websocket.Accept(upgrade, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       []string{wsAuthSubprotocol},
		CompressionMode:    websocket.CompressionNoContextTakeover,
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	who := principalOf(r.Context())
	access := httpauth.Socket(who.Role)
	if access.Expired(who.Kind, who.ExpiresAt, h.readOnlySessionsAllowed) {
		cancel()
		_ = conn.Close(wsCloseReadOnlyExpired, "read-only session expired")
		return
	}
	if !who.ExpiresAt.IsZero() {
		expCtx, expCancel := expiringContext(ctx, who.ExpiresAt)
		defer expCancel()
		go func() {
			<-expCtx.Done()
			if ctx.Err() == nil {
				_ = conn.Close(wsCloseReadOnlyExpired, "session expired")
				cancel()
			}
		}()
	}
	c := &client{cancel: cancel, done: ctx.Done(), hub: h, conn: conn, subs: map[[2]string]bool{}, since: time.Now(),
		device: who.ID, role: who.Role, kind: who.Kind, scopes: slices.Clone(who.Scopes), expiresAt: who.ExpiresAt,
		delta:    access.Delta() && wantsFeature(r, featureSessionsDelta),
		listMode: access.List() && wantsFeature(r, featureSessionsList), have: map[string]map[string][]byte{},
		urlFeatures: urlFeatures(r), acceptLang: i18n.FromRequest(r), meta: requestClientOf(r.Context()).socketMeta(ctx.Done())}
	c.extSocket = extsocket.New(who.Manager, c.scopes, access.HideSpaces(func() bool { return h.sessionAccess().HideSpaces(r) }), h.reg().MachineOwner,
		h.extensionSessionSpace, c.socketSubscribed, h.toldTo(r).Socket())
	appCtx := ctx
	if access.ReadOnly() {
		// A 4001 handshake owns the transport until its close frame goes out.
		// Cancel subscriptions and other application work as soon as access ends.
		var stopWork context.CancelFunc
		appCtx, stopWork = context.WithCancel(ctx)
		defer stopWork()
		c.done, c.meta.done = appCtx.Done(), appCtx.Done()
		c.cancel = func() {
			stopWork()
			if !c.readOnlyRejected.Load() {
				cancel()
			}
		}
	}
	c.out = make(chan []byte, 512)
	c.terminal = socketflow.NewTerminalQueue(socketflow.DefaultTerminalFrames, socketflow.DefaultTerminalBytes, &h.traffic.flow)
	c.bootstrap = socketflow.NewBootstrap(nil)
	c.traffic = h.requestTrafficAttribution(r, who)
	c.startSocketTraffic(strings.Contains(upgrade.Header().Get("Sec-WebSocket-Extensions"), "permessage-deflate"))
	c.uiConnection = randomHex(24)
	c.uiRequests = make(chan struct{}, 8)
	c.uiManagers = map[string]bool{}
	c.extTerm = extterminal.NewConn()
	if c.listMode {
		h.sessionListIndex() // before registration: never seed the index under h.mu
	}
	h.mu.Lock()
	if h.socketUnavailableLocked(c) {
		h.mu.Unlock()
		cancel()
		if access.ReadOnly() {
			_ = conn.Close(wsCloseReadOnlyExpired, "read-only session unavailable")
		} else {
			_ = conn.CloseNow()
		}
		return
	}
	putEntry(&h.wsConnections, c, struct{}{})
	h.mu.Unlock()
	var session *httpauth.DeviceSession
	var writerDone chan struct{}
	defer func() {
		cancel()
		_ = conn.CloseNow()
		if writerDone != nil {
			<-writerDone
		}
		c.rotateSocketTraffic(time.Now(), true)
		h.deviceSessionDisconnected(session, c, err)
		h.dropClient(c)
		c.mu.Lock()
		subs := c.subs
		c.subs = map[[2]string]bool{}
		c.mu.Unlock()
		for k := range subs {
			if m := h.reg().MachineByID(k[0]); m != nil {
				// Each unwatch on its own: one node slow to answer holds up neither the others nor what follows here.
				m.watcherLeft(k[1])
				go m.syncUnwatch(k[1])
			}
		}
		h.terminalDrop(c)
		h.fullDrop(c)
		if c.terminal != nil {
			c.terminal.Close()
		}
		h.uiConnectionGone(c)
		for _, manager := range c.extTerm.Managers() {
			_ = h.notifyBus(manager, extwire.EventExtTerminalConnectionGone, h.uiPrincipal(c))
		}
		c.subWG.Wait()
	}()

	// Track registration too: shutdown must not miss a newly hijacked connection.
	session = h.deviceSessionConnected(r.WithContext(ctx))
	if session != nil {
		// Normal client cancellation is not a hub shutdown.
		session.SetContext(r.Context())
		c.deviceSessionID = session.ID()
	}
	if !h.registerAndReplay(r, c, h.helloFor(who)) {
		if access.ReadOnly() {
			_ = conn.Close(wsCloseReadOnlyExpired, "read-only session unavailable")
		}
		return
	}
	if !access.ReadOnly() {
		go h.fleetClientsChanged() // an app that takes elicitations (fleet_link.go)
	}

	writerDone = make(chan struct{})
	go func() {
		defer close(writerDone)
		defer c.cancel()
		session.WriterStopped(c.writeWS(ctx, conn, func(hb heartbeatConfig) {
			session.Heartbeat(h.deviceSessionWriter(), hb.Interval)
			if err := setHeartbeatKeepAlive(upgrade.conn, hb); err != nil {
				h.logf("websocket keepalive: %v", err)
			}
		}))
	}()

	c.sendJSON(proto.NewMachinesEvent(localizedMachines(c.lang(), h.reg().MachineList())))
	if wantsCounts(c) {
		h.mu.Lock()
		for _, frame := range h.countsMessages() {
			c.queue(frame)
		}
		h.mu.Unlock()
	}
	if c.listMode {
		h.sessionListNotice(c)
	} else {
		for _, m := range h.reg().MachinesNow() {
			h.snapshotSessions(c, m)
		}
	}
	h.sendPendingInteractions(c, false)
	h.sendDesktops(c)
	c.bootstrap.Publish(c.out, true)

	for {
		_, data, readErr := conn.Read(ctx)
		if readErr != nil {
			err = readErr
			s := websocket.CloseStatus(readErr)
			c.clean = s == websocket.StatusNormalClosure || s == websocket.StatusGoingAway
			return
		}
		if c.meter != nil {
			c.meter.read.add(int64(len(data)))
		}
		if !h.dispatchClientFrame(appCtx, c, data) {
			_ = conn.Close(websocket.StatusGoingAway, "hub restarting")
			return
		}
	}
}

func (h *Hub) dispatchClientFrame(ctx context.Context, client *client, data []byte) bool {
	if h.quiesce.begin() {
		defer h.quiesce.end()
		ctx = withQuiesceHeld(ctx)
	}
	if h.stopping.Load() || h.quiesce.switching.Load() {
		return false
	}
	h.onClientMessage(ctx, client, data)
	return true
}

func (h *Hub) onClientMessage(ctx context.Context, c *client, data []byte) {
	var msg struct {
		Type          string          `json:"type"`
		MachineID     string          `json:"machine_id"`
		SessionID     string          `json:"session_id"`
		InteractionID string          `json:"interaction_id"`
		DeliveryID    string          `json:"delivery_id"`
		SinceSeq      int             `json:"since_seq"`
		LazyImages    bool            `json:"lazy_images"`
		FoldWork      bool            `json:"fold_work"`
		DeviceName    string          `json:"device_name"`
		DeviceID      string          `json:"device_id"` // register_phone / register_desktop: the app's id for pushes
		Platform      string          `json:"platform"`
		Simulator     *bool           `json:"simulator"`
		Tools         []proto.Tool    `json:"tools"`
		CallID        string          `json:"call_id"`
		Content       []proto.Content `json:"content"`
		IsError       bool            `json:"is_error"`
		Epoch         string          `json:"epoch"`
		AfterSeq      int             `json:"after_seq"`
		Manual        bool            `json:"manual"` // seen: the user pressed Mark as read (#7356)
		ObservedAt    time.Time       `json:"observed_at,omitzero"`

		RequestID      string `json:"request_id"`
		LocalMachineID string `json:"local_machine_id"`
		Nonce          string `json:"nonce"`

		// terminal_subscribe, terminal_input: the grid the app drives the terminal at (docs/integrations/terminal.md)
		Control  *termCtl                `json:"control"`
		Takeover bool                    `json:"takeover"`
		Fit      bool                    `json:"fit"`
		Pace     devicewire.TerminalPace `json:"pace"`
		Text     string                  `json:"text"`
		Scroll   int                     `json:"scroll"`
		At       []int                   `json:"at"`
		// terminal_input: a tap on a terminal the app drives, at a cell of its screen ([column, row], 0-based)
		Click []int `json:"click"`
		// fs_watch: the folders of machine_id this browser has open, and whether it shows cwd's Git status (fswatch.go)
		Cwd   string   `json:"cwd"`
		Paths []string `json:"paths"`
		Git   bool     `json:"git"`
		// herdr_open, herdr_input, herdr_resize, herdr_ack, herdr_focus: the web's full herdr view (herdrclient.go)
		ID    string `json:"id"`
		Data  string `json:"data"`
		B64   string `json:"b64"`
		Cols  int    `json:"cols"`
		Rows  int    `json:"rows"`
		Bytes int64  `json:"bytes"`
		Focus bool   `json:"focus"`
		// terminal_input: one mouse event on a terminal the app drives (feature terminal_mouse, docs/integrations/terminal.md "Mouse")
		Mouse *termMouse `json:"mouse"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	access := httpauth.Socket(c.role)
	if !access.Accept(msg.Type, extsocket.Command, func() bool { return h.rejectDisabledReadOnly(c) }) {
		return
	}
	h.mu.Lock()
	c.activeAt = time.Now()
	h.syncDeviceRelayPresence(c)
	h.mu.Unlock()
	if !access.Dispatch(msg.Type) {
		return
	}
	switch msg.Type {
	case string(devicewire.DevicePrefFrameDevicePrefReady):
		h.readyDevicePrefs(c, data)
	case string(devicewire.DevicePrefFrameDevicePrefReceipt):
		c.relay.Receipt(data)
	case "extension_ui_stream":
		h.forwardUIStream(ctx, c, data)
	case string(extwire.ExtTerminalActionOpen), string(extwire.ExtTerminalActionSubscribe), string(extwire.ExtTerminalActionInput), string(extwire.ExtTerminalActionResize), string(extwire.ExtTerminalActionClose):
		c.extTerm.Forward(ctx, access.ExtensionTerminal(c.uiConnection), data, c.sendJSON, h.defaultOwner, h.extTerminalCall(c))
	case "client_hello":
		h.onClientHello(c, data)
		c.rotateSocketTraffic(time.Now(), false)
	case "notify_ack":
		h.ackNotify(c, msg.DeliveryID)
	case "ping":
		h.onAppPing(c, data)
	case "terminal_subscribe":
		if !extterminal.AdmitSubscription(access.Full(), paneAddress(msg.SessionID), msg.MachineID, msg.SessionID, &msg.Control, &msg.Takeover, func(e proto.TerminalErrorEvent) { c.sendJSON(e) }, func() {
			c.sendTerm(termControlMessage(msg.MachineID, msg.SessionID, "unsupported", nil, i18n.T(c.lang(), "hub-http.watch_only")))
		}) {
			return
		}
		h.terminalSubscribeFit(ctx, c, msg.MachineID, msg.SessionID, msg.Epoch, msg.AfterSeq, msg.Control, msg.Takeover, msg.Fit && msg.Control != nil, msg.Pace)
	case "terminal_input":
		h.terminalInput(c, msg.MachineID, msg.SessionID, msg.Text, msg.Control, msg.Scroll, msg.At)
		if len(msg.Click) == 2 {
			h.terminalClick(c, msg.MachineID, msg.SessionID, msg.Click[0], msg.Click[1])
		}
		if msg.Mouse != nil {
			h.terminalMouse(c, msg.MachineID, msg.SessionID, *msg.Mouse)
		}
	case "terminal_unsubscribe":
		h.terminalUnsubscribe(c, msg.MachineID, msg.SessionID)
	case "terminal_output_auth":
		h.terminalOutputAuth(ctx, c, msg.MachineID, msg.SessionID, msg.LocalMachineID, msg.Nonce)
	case "terminal_replay":
		h.terminalReplay(c, msg.MachineID, msg.SessionID, msg.RequestID, msg.Epoch, msg.AfterSeq)
	case "fs_watch":
		h.fsWatchSet(c, msg.MachineID, cleanFsWatch(msg.Cwd, msg.Paths, msg.Git))
	case "herdr_open":
		h.herdrOpen(ctx, c, msg.MachineID, msg.ID, msg.SessionID, msg.Cols, msg.Rows, msg.Focus)
	case "herdr_input":
		h.herdrInput(c, msg.ID, msg.Data, msg.B64)
	case "herdr_resize":
		h.herdrResize(c, msg.ID, msg.Cols, msg.Rows)
	case "herdr_ack":
		h.herdrAck(c, msg.ID, msg.Bytes)
	case "herdr_close":
		h.herdrClose(c, msg.ID)
	case "herdr_focus": // a view shows another session or pane: herdr's focus moves with it (herdrclient.go)
		h.herdrFocus(c, msg.ID, msg.SessionID)
	case "subscribe":
		m := h.reg().MachineByID(msg.MachineID)
		if m == nil {
			return
		}
		if !access.Subscribe(m.cfg.ID, msg.SessionID, h.scopedPublicSession, c.extSocket.SessionVisible) {
			return
		}
		// A deletion either clears this watch or is visible before it is added.
		key := [2]string{m.cfg.ID, msg.SessionID}
		h.mu.Lock()
		if m.conversationDeleted(msg.SessionID) {
			h.mu.Unlock()
			c.sendJSON(sessioncache.DeletedConversationEvent(m.cfg.ID, msg.SessionID))
			return
		}
		a := h.audienceLocked()
		c.mu.Lock()
		already := c.subs[key]
		c.subs[key] = true
		c.lazy, c.fold = c.lazy || msg.LazyImages, c.fold || msg.FoldWork
		c.mu.Unlock()
		a.subscribe(c, key)
		h.mu.Unlock()
		if !already {
			m.watcherJoined(msg.SessionID)
			h.fleetClientsChanged()
		}
		h.sendLiveText(c, m.cfg.ID, msg.SessionID)
		m.replayLiveTools(c, msg.SessionID)
		// Watch setup can wait for the node and must leave the socket reader free.
		c.subWG.Start(ctx, key, func() { m.syncWatchWithRetry(ctx, msg.SessionID) }, func(sub context.Context) {
			h.sendBacklog(sub, c, m, msg.SessionID, msg.SinceSeq)
		})
	case "unsubscribe":
		m := h.reg().MachineByID(msg.MachineID)
		if m == nil {
			return
		}
		key := [2]string{m.cfg.ID, msg.SessionID}
		h.mu.Lock()
		c.mu.Lock()
		had := c.subs[key]
		delete(c.subs, key)
		c.mu.Unlock()
		h.bus.audience.unsubscribe(c, key)
		h.mu.Unlock()
		c.subWG.Cancel(key)
		if had {
			m.watcherLeft(msg.SessionID)
			h.fleetClientsChanged()
			go m.syncUnwatch(msg.SessionID)
		}
	case "register_phone":
		simulator := msg.Simulator != nil && *msg.Simulator
		tools, cli := httpauth.SplitRuntimeCLI(msg.Tools)
		if cli && len(tools) == 0 {
			// Only a script-driven simulator gets runtime CLI access.
			h.mu.Lock()
			wasPhone := c.phone
			c.runtimeCLI, c.sim, c.name, c.since = true, simulator, msg.DeviceName, time.Now()
			h.syncDeviceRelayPresence(c)
			c.phone, c.phonePhysical, c.phoneToolNames = false, false, nil
			h.ext.phoneReady.Drop(c, c.device, c.since)
			h.mu.Unlock()
			h.noteClientAppSimulator(c, simulator)
			if wasPhone {
				h.devicesChanged()
			}
			return
		}
		deviceID := cmp.Or(msg.DeviceID, c.device, "legacy")
		h.mu.Lock()
		c.phone, c.sim, c.name, c.since, c.pushDevice = true, simulator, msg.DeviceName, time.Now(), msg.DeviceID
		c.runtimeCLI, c.phoneID = cli, deviceID
		h.syncDeviceRelayPresence(c)
		c.phonePhysical = msg.Simulator != nil && !simulator && principalOf(ctx).facts().UserDeviceWrite()
		c.phoneToolNames = map[string]bool{}
		for _, tool := range tools {
			c.phoneToolNames[tool.Name] = true
		}
		h.phoneReadyLocked(c, msg.Platform)
		h.mu.Unlock()
		h.noteClientAppSimulator(c, simulator)
		h.devicesChanged()
		if !httpauth.PersistPhone(c.device) {
			// Pairing registrations are transient. The device re-registers after exchanging its token.
			return
		}
		// Reissue pending push-start answers off the reader when the device returns.
		h.live.phoneConnectedLater(msg.DeviceID, c.device)
		h.setPhoneTools(db.PhoneToolRegistration{DeviceID: deviceID, Platform: msg.Platform, CredentialID: c.device, Tools: tools})
	case "register_desktop":
		h.registerDesktop(c, msg.DeviceName, msg.DeviceID)
	case "unregister_desktop":
		h.unregisterDesktop(c)
	case "seen":
		if m := h.reg().MachineByID(msg.MachineID); m != nil && msg.SessionID != "" && h.allowSeen(ctx, msg.Manual) {
			h.markSeen(m.cfg.ID, msg.SessionID, msg.Manual, msg.ObservedAt)
		}
	case "interaction_seen":
		if c.isHeadset() {
			h.reported.headsets.Seen(c, c.device, data)
		}
		if access.UserSeen(c.runtimeCLI, msg.InteractionID) {
			h.markInteractionSeen(msg.InteractionID)
		}
	case "wearing_state":
		if c.isHeadset() && access.Wearing(c.runtimeCLI) {
			h.reported.headsets.Wearing(c, c.device, data)
		}
	case "tool_result":
		h.phoneReplies.Deliver(msg.CallID, proto.ToolResult{Content: msg.Content, IsError: msg.IsError})
	case "device_relay_register":
		h.onDeviceRelayRegister(c, data)
	case "device_relay_unregister":
		h.deviceRelay.Unregister(c.relay, data)
	case "device_relay_result":
		h.deviceRelay.Result(c.relay, data)
	}
}

// backlogPages caps catch-up at 4,000 items and signals remaining pages.
const backlogPages = sessioncache.BacklogMaxPages

func (m *Machine) cacheSession(sid string) (sessioncache.Key, sessioncache.Session) {
	row, listed := m.session(sid)
	return sessioncache.NewKey(m.cfg.ID, sid), sessioncache.NewSession(listed, listed && row.Assistant && row.PaneID == "",
		m.conversationDeleted(sid) || listed && row.IsDeleted(), row.Rev)
}

func (h *Hub) sendBacklog(ctx context.Context, c *client, m *Machine, sid string, since int) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defer h.enterForegroundRead(m)()
	c.mu.Lock()
	lazy, fold, platform := c.lazy, c.fold, c.meta.Platform
	c.mu.Unlock()
	key, session := m.cacheSession(sid)
	tip := m.backlogTip(&h.sessionCache, key, sid)
	policy := sessioncache.NewBacklogRetryPolicy(sessioncache.DefaultBacklogRetryDelays, sessioncache.DefaultBacklogAttemptTimeout, func(err error) bool { return !errors.Is(err, errOffline) })
	h.sessionCache.RunBacklog(ctx, key, session, sid, since, lazy, fold, !m.reachable(), tip.Seq(), policy, sessioncache.NewBacklogCallbacks(
		func(callCtx context.Context, params map[string]any, out *sessioncache.Page) error {
			return m.call(callCtx, "session.items", params, out)
		},
		func(res sessioncache.Page, moreAfter, batchMore bool) bool {
			if !res.Stale() {
				h.noteInlineViewPage(m.cfg.ID, sid, res.Items(), res.History(), res.MoreAfter())
			}
			items := res.Items()
			if since == 0 {
				items = h.markSettledReplyPlaceholders(ctx, m, sid, items)
			}
			items = transcripttext.ClientItems(c.lang(), transcripttext.DrawsOf(platform, c.has), transcripttext.Items(c.lang(), h.withInjected(items)))
			if lazy {
				items = proto.WithoutImageData(items)
			}
			opts := itemsFrameOpts{
				machineID: m.cfg.ID, sessionID: sid, items: items, backlog: true, moreAfter: moreAfter, batchMore: batchMore,
				span:    itemSpan{History: res.History(), FromSeq: res.FromSeq(), ToSeq: res.ToSeq(), ClearFloorSeq: res.ClearFloorSeq(), CommittedToSeq: res.CommittedToSeq()},
				partial: res.Partial(), fallback: res.Fallback(), stale: res.Stale(),
			}
			if since == 0 {
				hasMore := res.HasMore()
				opts.hasMore = &hasMore
			}
			if frames, err := marshalItemsFrames(opts); err == nil {
				if !m.conversations.QueueBacklog(sid, m.conversationDeleted, func() {
					sessioncache.QueueBacklog(ctx, frames, c.queue)
				}) {
					if ctx.Err() == nil {
						c.sendJSON(sessioncache.DeletedConversationEvent(m.cfg.ID, sid))
					}
					return false
				}
			}
			return true
		},
		func(after int, err error) {
			_, raw := callErrBytes(c.lang(), err)
			c.sendJSON(sessioncache.BacklogErrorFrame(raw, m.cfg.ID, sid, since, after, err, tip))
		},
	))
}

// itemSpan passes the node's transcript bounds through to clients.
type itemSpan struct {
	History        string `json:"history,omitempty"`
	FromSeq        *int   `json:"from_seq,omitempty"`
	ToSeq          *int   `json:"to_seq,omitempty"`
	ClearFloorSeq  *int   `json:"clear_floor_seq,omitempty"`
	CommittedToSeq *int   `json:"committed_to_seq,omitempty"`
}

func (h *Hub) rejectClientWS(w http.ResponseWriter, r *http.Request, code string, reason error) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{wsAuthSubprotocol}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if wsjson.Write(ctx, conn, compat.ProtocolRejectionHello(h.version, h.build.Number)) == nil {
		_ = wsjson.Write(ctx, conn, compat.ProtocolRejectionError(code, i18n.Localize(reason, h.requestLang(r))))
	}
	_ = conn.Close(websocket.StatusPolicyViolation, code)
}

// rejectClientHello closes a live socket whose client_hello declared a protocol below the floor
// after the handshake had already passed. The error frame matches the handshake rejection shape.
func (h *Hub) rejectClientHello(c *client, code string, reason error) {
	c.frameMu.Lock() // writeWS waits, then finds the socket closed: no queued frame comes between the error and the close
	defer c.frameMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = wsjson.Write(ctx, c.conn, compat.ProtocolRejectionError(code, i18n.Localize(reason, c.lang())))
	_ = c.conn.Close(websocket.StatusPolicyViolation, code)
}

func (h *Hub) failureBudget() httpauth.FailureBudget {
	book := func(l *authLimiter, config func() SecurityConfig) httpauth.FailureBook {
		return httpauth.FailureBook{
			Retry: func(k string, t time.Time) time.Duration { return l.retry(k, t, config()) },
			Fail:  func(k string, t time.Time) int { return l.fail(k, t, config()) },
		}
	}
	limits := func() SecurityConfig { return h.cfg.Security }
	return httpauth.FailureBudget{
		Device:         book(&h.devtok.failures, limits),
		Extension:      book(&h.devtok.extFailures, limits),
		Proxy:          book(&h.devtok.proxyFailures, h.publicAdminLimits),
		ProxyExtension: book(&h.devtok.proxyExtFailures, h.publicAdminLimits),
		SourceKey:      authSourceKey, ProxyKey: authProxyPeerKey,
		Public:      func(r *http.Request) bool { return h.sourceOf(r) == sourcePublic },
		Forwarded:   func(r *http.Request) bool { _, ok := forwardedOf(r); return ok },
		PeerRefused: federation.NotePeerAuthRefused,
		Error:       h.securityError,
	}
}

func (h *Hub) clientAdmission() httpauth.ClientAdmission[principal] {
	return httpauth.ClientAdmission[principal]{
		Mux: h.apiMux, Facts: principal.facts,
		Bind: func(r *http.Request, who principal) *http.Request {
			var c requestClient
			if who.signed != nil {
				c = who.signed.client()
			} else {
				c = declaredClient(r)
			}
			ctx := context.WithValue(r.Context(), principalKey{}, who)
			return r.WithContext(context.WithValue(ctx, requestClientKey{}, c))
		},
		Stopping:     func() bool { return h.stopping.Load() || h.quiesce.switching.Load() },
		AwaitManager: h.slot.AwaitManager, AwaitHello: h.bus.initialHello.Await, Check: func(ctx context.Context) (string, error) {
			return requestClientOf(ctx).incompatibility(h.admissionPolicy())
		},
		RejectWS: h.rejectClientWS,
	}
}

func (h *Hub) trustedProxyVerifier() *httpauth.ProxyAssertionVerifier {
	h.public.mu.RLock()
	v := h.public.trustedProxy
	h.public.mu.RUnlock()
	return v
}

func (h *Hub) requestAuth() httpauth.RequestAuth[principal] {
	var proxyHeader string
	if h.cfg != nil && h.cfg.Security.TrustedProxy != nil {
		proxyHeader = h.cfg.Security.TrustedProxy.Header
	}
	var proxyAuth func(*http.Request, string) (principal, bool)
	if h.cfg != nil && h.cfg.Security.TrustedProxy != nil {
		proxyAuth = func(r *http.Request, raw string) (principal, bool) {
			v := h.trustedProxyVerifier()
			if v == nil {
				return principal{}, false
			}
			// Always gate on the immediate transport peer (remoteIP), never X-Forwarded-For or Forwarded.
			if _, forwarded := forwardedOf(r); forwarded {
				return principal{}, false
			}
			id, err := v.Verify(remoteIP(r), raw)
			if err != nil {
				return principal{}, false
			}
			return principalFromIdentity(id), true
		}
	}
	return httpauth.RequestAuth[principal]{
		Client: h.clientAdmission(), Budget: h.failureBudget(), Proof: h.proofSource(), Modes: h.modeAccess(),
		Component: h.busCaller, BindComponent: func(r *http.Request, p httpauth.Principal) *http.Request {
			return r.WithContext(context.WithValue(r.Context(), principalKey{}, principalFromIdentity(p)))
		},
		Admin: func(w http.ResponseWriter, r *http.Request) (*http.Request, bool, bool) {
			return h.adminCore().TryReadOnlyAuth(w, r)
		},
		Local:             forwardedLocal,
		ProxyAssertion:    proxyAuth,
		ProxyAssertionHdr: proxyHeader,
		VerifyURL:         h.verifySignedURL,
		Resolve: func(ctx context.Context, tok string) (principal, bool, error) {
			return h.devtok.devices.Resolve[principal](ctx, tok, h.credentialLookupDeps())
		},
		Extension: h.authorizeExtension, FromIdentity: principalFromIdentity,
		Reach: func(r *http.Request, manager string) error {
			return h.managerSelector().Reach(r, manager, h.apiMux, h.reg().MachineOwner, h.interactionOwner, h.conversationOwner)
		},
		Signed:          signedURLOf,
		ReadOnlyEnabled: h.readOnlySessionsAllowed, DisconnectReadOnly: h.disconnectReadOnlyClients,
		Spoken: h.spoken, Touch: h.touchDeviceToken,
		Peer:        func(ctx context.Context, p principal) { federation.NotePeerAuth(ctx, peerIdentityOf(p)) },
		PairContext: h.pairContext, Expiring: expiringContext, Observe: h.observeClientRequest,
	}
}
