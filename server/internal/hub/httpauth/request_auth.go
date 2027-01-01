package httpauth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	RoleExtension    = "extension"
	CodeOtherManager = "other_manager"
	BusTokenPrefix   = "jb_"
)

// RequestAuth composes the credential authorities for the protected HTTP mux.
// P stays opaque here. The root binds the live connection and signed client.
type RequestAuth[P any] = requestAuth[P]
type requestAuth[P any] struct {
	Client             ClientAdmission[P]
	Budget             FailureBudget
	Proof              ProofSource
	Modes              ModeAccess
	Component          func(http.ResponseWriter, *http.Request, ...string) (db.BusIdentity, bool)
	BindComponent      func(*http.Request, Principal) *http.Request
	Admin              func(http.ResponseWriter, *http.Request) (*http.Request, bool, bool)
	Local              func(*http.Request) bool
	ProxyAssertion     func(*http.Request, string) (P, bool)
	ProxyAssertionHdr  string
	VerifyURL          func(*http.Request) (P, bool, error)
	Resolve            func(context.Context, string) (P, bool, error)
	Extension          func(context.Context, string, *http.Request) (P, bool, bool, string, bool)
	FromIdentity       func(Principal) P
	Reach              func(*http.Request, string) error
	Signed             func(context.Context) bool
	ReadOnlyEnabled    func() bool
	DisconnectReadOnly func()
	Spoken             func(P, *http.Request, []byte) bool
	Touch              func(string)
	Peer               func(context.Context, P)
	PairContext        func(context.Context, P) (context.Context, context.CancelFunc)
	Expiring           func(context.Context, time.Time) (context.Context, context.CancelFunc)
	Observe            func(http.Handler, http.ResponseWriter, *http.Request, P)
}

type FailureBook = failureBook
type failureBook struct {
	Retry func(string, time.Time) time.Duration
	Fail  func(string, time.Time) int
}

type FailureBudget = failureBudget
type failureBudget struct {
	Device, Extension, Proxy, ProxyExtension FailureBook
	SourceKey, ProxyKey                      func(*http.Request) string
	Public, Forwarded                        func(*http.Request) bool
	PeerRefused                              func(context.Context)
	Error                                    func(http.ResponseWriter, *http.Request, int, string, int)
}

func (h failureBudget) RateLimited(w http.ResponseWriter, r *http.Request, extension bool) bool {
	key, now := h.SourceKey(r), time.Now()
	retry := h.Device.Retry(key, now)
	if extension {
		retry = max(retry, h.Extension.Retry(key, now))
	}
	if peer := h.ProxyKey(r); peer != "" {
		retry = max(retry, h.Proxy.Retry(peer, now))
		if extension {
			retry = max(retry, h.ProxyExtension.Retry(peer, now))
		}
	}
	if retry > 0 {
		retryAfter(w, retry)
		h.Error(w, r, http.StatusTooManyRequests, "rate_limited", 0)
	}
	return retry > 0
}

func (h failureBudget) Failed(r *http.Request, extension bool) int {
	failed, total := h.Device, h.Proxy
	if extension {
		failed, total = h.Extension, h.ProxyExtension
	}
	now := time.Now()
	count := failed.Fail(h.SourceKey(r), now)
	if peer := h.ProxyKey(r); peer != "" {
		total.Fail(peer, now)
	}
	return count
}

// Failure is what every failed credential from the internet goes through, once the credential has been checked
// (#25557): a blocked source or proxy is refused 429 (refused true, the response written); otherwise the failure is
// counted and failures is the source's count for the caller's refusal. Requests that are not public, and those a mesh
// member forwarded (it counts them itself, peer_http.go memberForward), are neither refused nor counted here. presented:
// the request carried a credential this hub read and refused (not a request without one); only then is the member
// told to count it (peerAuthRefused).
func (h failureBudget) Failure(w http.ResponseWriter, r *http.Request, extension, presented bool) (failures int, refused bool) {
	if h.Forwarded(r) {
		if presented {
			h.PeerRefused(r.Context())
		}
		return 0, false
	}
	if !h.Public(r) {
		return 0, false
	}
	if h.RateLimited(w, r, extension) {
		return 0, true
	}
	return h.Failed(r, extension), false
}

func (h requestAuth[P]) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == extwire.ComponentNotifyPath &&
			strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+BusTokenPrefix) {
			ident, ok := h.Component(w, r, bus.RoleComponent)
			if ok {
				w.Header().Set("Cache-Control", "no-store")
				p := Principal{ID: ident.ID, Name: ident.Name, Role: ident.Role}
				next.ServeHTTP(w, h.BindComponent(r, p))
			}
			return
		}
		public := h.Budget.Public(r)
		// Strip any incoming proxy-assertion header unconditionally so it never leaks downstream or to logs.
		proxyTok, proxyPresent, r := TakeProxyAssertion(r, h.ProxyAssertionHdr)
		tok, signedAuth, r := Credential(r)
		if tok == "" && !signedAuth && !proxyPresent && ReadOnlySessionRoute(r.URL.Path) {
			if r2, handled, authorized := h.Admin(w, r); handled {
				if !authorized {
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				h.Observe(next, w, r2, h.FromIdentity(Principal{Role: "admin"}))
				return
			}
		}
		// Extension failures use a separate budget so a manager's extensions cannot lock out user devices.
		ext := strings.HasPrefix(tok, ExtTokenPrefix)
		webBundle := IsWebBundleOwnerRoute(h.Client.Mux, r)
		if forwarded := h.Budget.Forwarded(r); webBundle && (forwarded || ext || strings.HasPrefix(tok, ViewLinkPrefix)) {
			RefuseWebBundleOwner(w)
			return
		}
		// A manager's proof is read here and goes no further: not to a manager, a log or anything that copies headers.
		proof, r := TakeManagerProof(r)
		// An offline manager cannot verify its extension proof. Return a retryable result without charging the address.
		if ext && public && h.Proof.Away(r.Context(), proof, true) {
			retryAfter(w, 5*time.Second)
			MarkRefused(w, r, extwire.RefusedManagerOffline)
			h.Budget.Error(w, r, http.StatusServiceUnavailable, codeManagerOffline, 0)
			return
		}
		var bound P
		var opens bool
		var missing string
		var ok, sure bool
		if h.Local(r) {
			bound, ok = h.FromIdentity(Principal{Role: RoleFull}), true
		} else if proxyPresent && h.ProxyAssertion != nil {
			// Fail closed whenever an assertion header is presented while trusted_proxy is enabled:
			// never fall back to another credential if the assertion is malformed or conflicts with Bearer/URL credentials.
			if tok == "" && !signedAuth && proxyTok != "" {
				bound, ok = h.ProxyAssertion(r, proxyTok)
			}
		} else if signedAuth {
			var err error
			if bound, ok, err = h.VerifyURL(r); err != nil {
				retryAfter(w, 5*time.Second)
				h.Budget.Error(w, r, http.StatusServiceUnavailable, CodeTokenStoreUnavailable, 0)
				return
			}
		} else if ext {
			bound, ok, opens, missing, sure = h.Extension(r.Context(), tok, r)
		} else {
			var err error
			if bound, ok, err = h.Resolve(r.Context(), tok); err != nil {
				// A store failure must not cause paired apps to forget valid credentials.
				retryAfter(w, 5*time.Second)
				h.Budget.Error(w, r, http.StatusServiceUnavailable, CodeTokenStoreUnavailable, 0)
				return
			}
		}
		if !ok && ext && !sure && (!public || h.Proof.proofVouches(r, proof, tok)) {
			// Count unverified public traffic, but let a vouched-for caller retry when its manager is unavailable.
			retryAfter(w, 5*time.Second)
			h.Budget.Error(w, r, http.StatusServiceUnavailable, CodeAuthorizeUnsure, 0)
			return
		}
		if !ok {
			failures, refused := h.Budget.Failure(w, r, ext, tok != "" || signedAuth || (proxyPresent && h.ProxyAssertion != nil))
			if refused {
				return
			}
			if ext && sure { // nobody's: a manager's relay holds its extensions' requests till its next bus connection
				if h.Proof.Away(r.Context(), proof, false) {
					// Still enrolled but unreachable: the relay may turn the 401 into a retryable 503. Revocation
					// removes the roster identity first, so its token refusal stays terminal.
					MarkRefused(w, r, extwire.RefusedManagerOffline)
				} else {
					MarkRefused(w, r, extwire.RefusedToken)
				}
			}
			h.Budget.Error(w, r, http.StatusUnauthorized, "", failures)
			return
		}
		p := h.Client.Facts(bound)
		if p.ProjectTodo && PTCRouteRefused(h.Client.Mux, r) { // a ptc_ credential reaches the integration routes only
			h.Budget.Error(w, r, http.StatusForbidden, "route_forbidden", 0)
			return
		}
		if public && p.ID == "" {
			h.Budget.Error(w, r, http.StatusForbidden, "master_token_local_only", 0)
			return
		}
		if webBundle && p.Role != RoleFull {
			RefuseWebBundleOwner(w)
			return
		}
		if p.Role == RoleExtension {
			// Public extensions must also present a fresh, single-use manager proof.
			if public {
				switch h.Proof.check(r, proof, tok, p.Manager) {
				case proofOK:
				case proofSkew:
					h.Budget.Error(w, r, http.StatusForbidden, codeClockSkew, 0)
					return
				case proofReplayed:
					h.Budget.Error(w, r, http.StatusForbidden, codeProofReplayed, 0)
					return
				case proofBusy:
					retryAfter(w, extwire.ProofWindow)
					h.Budget.Error(w, r, http.StatusTooManyRequests, codeProofBusy, 0)
					return
				default:
					failures, refused := h.Budget.Failure(w, r, ext, true)
					if refused {
						return
					}
					h.Budget.Error(w, r, http.StatusForbidden, "extension_token_local_only", failures)
					return
				}
			}
			if ok, scope := opens, missing; !ok {
				if scope == extwire.ScopeAgentsPermissionMode { // audited like every refused mode (extension_modes.go)
					h.Modes.RefuseModeScope(w, r, p)
					return
				}
				body := apierr.Body(http.StatusForbidden, "permission_denied", errors.New("this extension was not granted this part of the hub's API"))
				if scope != "" {
					body["scope"] = scope
				}
				writeErrorBody(w, http.StatusForbidden, body)
				return
			}
			// Its manager's machines, sessions and cards only (ownership.go extensionReach).
			if err := h.Reach(r, p.Manager); err != nil {
				writeErrCode(w, http.StatusForbidden, CodeOtherManager, err)
				return
			}
		} else if p.Role == RoleScoped {
			if !authorizeScopedDevice(h.Client.Mux, w, r, p) {
				return
			}
		} else if p.Role == RoleReadOnly {
			if !ReadOnlyEnabled(p.Kind, h.ReadOnlyEnabled) {
				h.DisconnectReadOnly()
				h.Budget.Error(w, r, http.StatusForbidden, "readonly_sessions_disabled", 0)
				return
			}
			if !authorizeReadOnly(h.Client.Mux, h.Signed, w, r, p) {
				return
			}
		} else if !p.ProjectTodo && !Allowed(p.Role, r.Method, r.URL.Path) { // ptc_: already held to its routes above
			msg := "this device can only read and answer"
			if p.Role == RoleLink || p.Role == RoleLinkPair {
				msg = "a Persona Link credential only opens its machine's link"
			} else if p.Role == RolePeer || p.Role == RolePeerPair {
				msg = "a peer credential only opens the mesh link"
			}
			writeErr(w, http.StatusForbidden, errors.New(msg))
			return
		}
		// Only the user's own device may send messaging writes.
		if RefuseMessagingWrite(w, r, p.UserDeviceWrite(), h.Spoken(bound, r, nil)) {
			return
		}
		if r = h.Client.Admit(w, r, bound); r == nil {
			return
		}
		if p.RegisteredDevice && !signedAuth {
			h.Touch(p.ID)
		}
		h.Peer(r.Context(), bound)
		if p.PairHash != "" && r.URL.Path == "/api/v1/ws" {
			ctx, cancel := h.PairContext(r.Context(), bound)
			defer cancel()
			r = r.WithContext(ctx)
		} else if !p.ExpiresAt.IsZero() && r.URL.Path != "/api/v1/ws" {
			ctx, cancel := h.Expiring(r.Context(), p.ExpiresAt)
			defer cancel()
			r = r.WithContext(ctx)
		}
		// Live responses default to no-store. Media can opt back into caching unless authenticated by a short-lived signed URL.
		w = AuthenticatedWriter(w, signedAuth)
		h.Observe(next, w, r, bound)
	})
}

// scopedDeviceRoute uses the same registered route pattern as extension
// authorization. A scoped device can receive only scopes for Agent integration.
func ScopedDeviceRoute(mux *http.ServeMux, r *http.Request) string {
	if mux == nil {
		return ""
	}
	_, pattern := mux.Handler(r)
	return DeviceScope(pattern)
}

// DeviceAgentScope: a scope a scoped device token may hold. Besides the Agent integration's, health.archive.read lets
// a consumer read the Health archive and nothing else (docs/assistant/health-archive.md "Credentials for a consumer").
// Each token is its own row: a new one leaves the old working until the owner revokes it, so a consumer rotates
// without a gap.
func DeviceAgentScope(scope string) bool {
	switch scope {
	case extwire.ScopeAgentsRead, extwire.ScopeAgentsControl, extwire.ScopeAgentsPermissionMode, assistantwire.ScopeA2A,
		extwire.ScopeHealthArchiveRead, extwire.ScopeConversationsQuietWrite:
		return true
	default:
		return false
	}
}

func ScopedPermissionDenied(w http.ResponseWriter, scope string) {
	body := apierr.Body(http.StatusForbidden, "permission_denied", errors.New("this credential cannot access this part of the hub API"))
	if scope != "" {
		body["scope"] = scope
	}
	writeErrorBody(w, http.StatusForbidden, body)
}

func authorizeScopedDevice(mux *http.ServeMux, w http.ResponseWriter, r *http.Request, p Principal) bool {
	scope := ScopedDeviceRoute(mux, r)
	if DeviceAgentScope(scope) && slices.Contains(p.Scopes, scope) {
		return true
	}
	ScopedPermissionDenied(w, scope)
	return false
}

// authorizeReadOnly enforces default-deny GET/HEAD + exact ServeMux pattern matching for roleReadOnly.
func authorizeReadOnly(mux *http.ServeMux, signed func(context.Context) bool, w http.ResponseWriter, r *http.Request, p principal) bool {
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/url-sign" && !signed(r.Context()) {
		return true
	}
	return AuthorizeReadOnly(w, r, mux, p.Scopes)
}

func ReadOnlyEnabled(kind string, enabled func() bool) bool { return kind == ViewLinkKind || enabled() }
