package httpauth

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
)

type ClientAdmission[P any] = clientAdmission[P]
type clientAdmission[P any] struct {
	Mux          *http.ServeMux
	Facts        func(P) Principal
	Bind         func(*http.Request, P) *http.Request
	Stopping     func() bool
	AwaitManager func(context.Context)
	AwaitHello   func(context.Context) bool
	Check        func(context.Context) (string, error)
	RejectWS     func(http.ResponseWriter, *http.Request, string, error)
}

func (p principal) ExtensionManager() string {
	if p.Role == RoleExtension {
		return p.Manager
	}
	return ""
}

// UserDeviceWrite says whether p is one of the user's own signed-in devices with a full credential: a device token the
// store holds, never the hub's token, a pairing code, an extension's token or a scoped, read-only or answer-only one.
func (p principal) UserDeviceWrite() bool {
	return p.RegisteredDevice && p.Role == RoleFull && p.ID != "" && p.PairHash == "" && p.Extension == ""
}

// Match the actual target as well as the mux pattern. Relayed requests
// can arrive without a pattern or with an outer handler's pattern.
func profileWriteRoute(route string) bool {
	switch route {
	case "PUT /api/v1/assistant", assistantwire.RoutePatchAssistantSettings,
		assistantwire.RouteTemplateSettings, assistantwire.RouteAutonomousAuditRollback:
		return true
	}
	return strings.HasPrefix(route, "POST /api/v1/assistant/autonomy/audit/") && strings.HasSuffix(route, "/rollback")
}

// AllowPersonRelay narrows the hub's person marker on routes that can
// change account settings. A full role alone also covers pairing codes
// and proxy assertions. Only a durable, unrestricted device qualifies.
func (p principal) AllowPersonRelay(r *http.Request, signed bool) bool {
	if profileWriteRoute(r.Pattern) || profileWriteRoute(r.Method+" "+r.URL.Path) {
		// The primary's verified peer identity carries registration and role but omits kind.
		device := p.Kind == "web" || p.Kind == "phone" || p.Kind == "other" || p.Kind == ""
		return device && !signed && p.UserDeviceWrite() && p.ExpiresAt.IsZero() && p.PairExpires.IsZero() &&
			!p.PairRedeemed && !p.ProjectTodo && len(p.Scopes) == 0 && p.Machine == ""
	}
	return true
}

// An authenticated URL supplies the entire declaration, even when a legacy signature carries none.
func (h clientAdmission[P]) Admit(w http.ResponseWriter, r *http.Request, p P) *http.Request {
	who := h.Facts(p)
	r = h.Bind(r, p)
	if compat.ProtocolExemptRole(who.Role) {
		return r
	}
	if h.Stopping() {
		if h.recoveryRequest(r) {
			return r
		}
		writeErr(w, http.StatusServiceUnavailable, i18n.Err("hub-selfupdate.err_restarting"))
		return nil
	}
	if r.URL.Path != "/api/v1/ws" {
		h.AwaitManager(r.Context())
	}
	code, err := h.Check(r.Context())
	if err == nil || h.recoveryRequest(r) || ScopedDeviceRoute(h.Mux, r) == assistantwire.ScopeA2A {
		if err == nil && r.URL.Path == "/api/v1/ws" && h.AwaitHello != nil && !h.AwaitHello(r.Context()) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "1")
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, i18n.Err("hub-assistant_link.offline"))
			return nil
		}
		return r
	}
	if allow, selfList := h.recoveryAdmitted(r, who, code); allow {
		if selfList {
			r = r.WithContext(compat.WithRecoverySelfList(r.Context()))
		}
		return r
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/ws" {
		h.RejectWS(w, r, code, err)
	} else {
		apierr.WriteProtocolConflict(w, code, err)
	}
	return nil
}

// recoveryAdmitted applies the code-aware part of the recovery whitelist: hub_too_old opens the
// update lifecycle, and both rejection codes let a device reach its own credential.
func (h clientAdmission[P]) recoveryAdmitted(r *http.Request, who Principal, code string) (allow, selfList bool) {
	if h.Mux == nil {
		return false, false
	}
	_, pattern := h.Mux.Handler(r)
	id := r.PathValue("id") // populated when admission runs inside a routed handler (tests/voice)
	if id == "" {
		id = compat.SelfTokenID(r.URL.Path)
	}
	return compat.RecoveryAdmit(code, pattern, id, who.ID)
}

func (h clientAdmission[P]) recoveryRequest(r *http.Request) bool {
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/browser-login/approve" {
		return true
	}
	if h.Mux == nil {
		return false
	}
	_, pattern := h.Mux.Handler(r)
	return compat.IsStaticRecoveryPattern(pattern)
}
