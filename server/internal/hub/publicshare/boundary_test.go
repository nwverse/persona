package publicshare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/shareproof"
)

type fakeBusCaller struct {
	fn func(ctx context.Context, method string, params any) (any, error)
}

func (f fakeBusCaller) Call(ctx context.Context, method string, params, out any) error {
	res, err := f.fn(ctx, method, params)
	if err != nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

type boundaryHost struct {
	Host
	cfg              *ConfigView
	isMember         bool
	admitMgmt        func(ctx context.Context, r *http.Request, fence httpauth.ShareFence) (devicewire.Caller, func(), int, string, string)
	admitSiteEditor  func(ctx context.Context, r *http.Request, enroll bool) (string, bool, string)
	admitAdmin       func(w http.ResponseWriter, r *http.Request) (string, bool)
	admitIngress     func(w http.ResponseWriter, r *http.Request, tokenKey string, now time.Time) (func(), bool)
	resolveRoute     func(ctx context.Context, req MachineRouteRequest) (string, *devicewire.ShareAuthority, int, string)
	verifyRespAuth   func(ctx context.Context, managerID string, expected *devicewire.ShareAuthority, got devicewire.ShareAuthority) bool
	resolvePublicMgr func(ctx context.Context, handle []byte) (string, bool)
	ownerLabels      func(ctx context.Context) (map[string]string, error)
	isAssistant      bool
	caller           buswire.Caller
}

func (h *boundaryHost) HubID() string                                 { return "hub-1" }
func (h *boundaryHost) IsMember() bool                                { return h.isMember }
func (h *boundaryHost) Config() *ConfigView                           { return h.cfg }
func (h *boundaryHost) RequestLang(*http.Request) i18n.Lang           { return i18n.En }
func (h *boundaryHost) MemberRefuses(http.ResponseWriter) bool        { return false }
func (h *boundaryHost) AdminWriteCheck(*http.Request) (string, error) { return "", nil }
func (h *boundaryHost) OriginConflict(string) bool                    { return false }
func (h *boundaryHost) SiteConfigCode(string) string                  { return "" }
func (h *boundaryHost) MeshCenterHubs() []HubRecordView               { return nil }
func (h *boundaryHost) TLSPin() (int, string)                         { return 0, "" }
func (h *boundaryHost) ManagerPresence(string) (bool, bool)           { return true, true }
func (h *boundaryHost) ManagerCaller(string) buswire.Caller           { return h.caller }
func (h *boundaryHost) IsAssistantSession(string, string) bool        { return h.isAssistant }

func (h *boundaryHost) AdmitShareManagement(ctx context.Context, r *http.Request, fence httpauth.ShareFence) (devicewire.Caller, func(), int, string, string) {
	return h.admitMgmt(ctx, r, fence)
}
func (h *boundaryHost) AdmitSoleOwnerSiteEditor(ctx context.Context, r *http.Request, enroll bool) (string, bool, string) {
	return h.admitSiteEditor(ctx, r, enroll)
}
func (h *boundaryHost) AdmitAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	return h.admitAdmin(w, r)
}
func (h *boundaryHost) AdmitPublicIngress(w http.ResponseWriter, r *http.Request, tokenKey string, now time.Time) (func(), bool) {
	return h.admitIngress(w, r, tokenKey, now)
}
func (h *boundaryHost) ResolveMachineShareRoute(ctx context.Context, req MachineRouteRequest) (string, *devicewire.ShareAuthority, int, string) {
	return h.resolveRoute(ctx, req)
}
func (h *boundaryHost) VerifyShareResponseAuthority(ctx context.Context, managerID string, expected *devicewire.ShareAuthority, got devicewire.ShareAuthority) bool {
	return h.verifyRespAuth(ctx, managerID, expected, got)
}
func (h *boundaryHost) ResolvePublicShareManager(ctx context.Context, handle []byte) (string, bool) {
	return h.resolvePublicMgr(ctx, handle)
}
func (h *boundaryHost) OwnerSubjectLabels(ctx context.Context) (map[string]string, error) {
	return h.ownerLabels(ctx)
}

func TestPublicShareBoundaryRefusalConcurrencyAndResponseAuthority(t *testing.T) {
	t.Run("management propagates gateway 429 busy with Retry-After and does not invoke relay", func(t *testing.T) {
		var relayed atomic.Int32
		host := &boundaryHost{
			admitMgmt: func(context.Context, *http.Request, httpauth.ShareFence) (devicewire.Caller, func(), int, string, string) {
				return devicewire.Caller{}, nil, http.StatusTooManyRequests, "busy", "1"
			},
			caller: fakeBusCaller{fn: func(context.Context, string, any) (any, error) {
				relayed.Add(1)
				return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
			}},
		}
		s := NewSharing(host)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
		req.Header.Set(assistantwire.ManagerHeader, "mgr-1")
		rec := httptest.NewRecorder()
		s.ForwardShareManagement(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" || relayed.Load() != 0 {
			t.Fatalf("status=%d retry=%q relayed=%d, want 429 Retry-After=1 relayed=0", rec.Code, rec.Header().Get("Retry-After"), relayed.Load())
		}
	})

	t.Run("public share ingress 429 rate_limited short-circuits before route resolution", func(t *testing.T) {
		var lookups atomic.Int32
		host := &boundaryHost{
			cfg: &ConfigView{HasSharing: true, SharingPublicOrigin: "https://share.example.test"},
			admitIngress: func(w http.ResponseWriter, _ *http.Request, _ string, _ time.Time) (func(), bool) {
				return nil, false
			},
			resolvePublicMgr: func(context.Context, []byte) (string, bool) {
				lookups.Add(1)
				return "mgr-1", true
			},
		}
		s := NewSharing(host)
		req := httptest.NewRequest(http.MethodGet, AgentSharePrefix+strings.Repeat("A", 64), nil)
		rec := httptest.NewRecorder()
		s.ForwardSharePublic(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "15" || lookups.Load() != 0 {
			t.Fatalf("status=%d retry=%q lookups=%d, want 429 Retry-After=15 lookups=0", rec.Code, rec.Header().Get("Retry-After"), lookups.Load())
		}
	})

	t.Run("public share rejects stale or revoked response authority as 404 and releases ingress", func(t *testing.T) {
		var released atomic.Int32
		host := &boundaryHost{
			cfg: &ConfigView{HasSharing: true, SharingPublicOrigin: "https://share.example.test"},
			admitIngress: func(w http.ResponseWriter, _ *http.Request, _ string, _ time.Time) (func(), bool) {
				w.Header().Set(shareproof.Acknowledgement, shareproof.Accepted)
				return func() { released.Add(1) }, true
			},
			resolvePublicMgr: func(context.Context, []byte) (string, bool) {
				return "mgr-1", true
			},
			verifyRespAuth: func(context.Context, string, *devicewire.ShareAuthority, devicewire.ShareAuthority) bool {
				return false // machine revoked or authority mismatch
			},
			caller: fakeBusCaller{fn: func(context.Context, string, any) (any, error) {
				return assistantwire.HTTPResponse{
					Status:         http.StatusOK,
					Body:           []byte(`{"title":"secret"}`),
					ShareAuthority: &devicewire.ShareAuthority{Issuer: "hub-1", Machine: "rev-box", Generation: "old"},
				}, nil
			}},
		}
		s := NewSharing(host)
		req := httptest.NewRequest(http.MethodGet, AgentSharePrefix+strings.Repeat("A", 64), nil)
		rec := httptest.NewRecorder()
		s.ForwardSharePublic(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d body=%s, want 404", rec.Code, rec.Body.String())
		}
		if rec.Header().Get(shareproof.Acknowledgement) != shareproof.Accepted {
			t.Fatalf("missing shareproof acknowledgement header")
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("revoked share payload leaked into response body")
		}
		if released.Load() != 1 {
			t.Fatalf("ingress release called %d times, want 1", released.Load())
		}
	})

	t.Run("AdminSessionOwner refuses missing authority store and unknown owner_subject", func(t *testing.T) {
		auth := devicewire.ShareAuthority{Issuer: "hub-1", Machine: "box-1", Generation: "g1"}
		host := &boundaryHost{
			admitAdmin: func(http.ResponseWriter, *http.Request) (string, bool) { return "admin-1", true },
			resolveRoute: func(context.Context, MachineRouteRequest) (string, *devicewire.ShareAuthority, int, string) {
				return "mgr-1", &auth, 0, ""
			},
			ownerLabels: func(context.Context) (map[string]string, error) {
				return nil, ErrAuthorityUnavailable
			},
		}
		s := NewSharing(host)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/sessions/box-1/s1/owner", strings.NewReader(`{"owner_subject":"sub-unknown"}`))
		req.SetPathValue("mid", "box-1")
		req.SetPathValue("sid", "s1")
		rec := httptest.NewRecorder()
		s.AdminSessionOwner(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("missing authority store status=%d, want 503", rec.Code)
		}

		host.ownerLabels = func(context.Context) (map[string]string, error) {
			return map[string]string{"sub-1": "Alice"}, nil
		}
		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/admin/sessions/box-1/s1/owner", strings.NewReader(`{"owner_subject":"sub-unknown"}`))
		req2.SetPathValue("mid", "box-1")
		req2.SetPathValue("sid", "s1")
		rec2 := httptest.NewRecorder()
		s.AdminSessionOwner(rec2, req2)
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("unknown owner_subject status=%d, want 400", rec2.Code)
		}
	})

	t.Run("route predicates match claim and catalog routes strictly", func(t *testing.T) {
		if !IsClaimRoute(httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/ownership-claim", nil)) {
			t.Fatal("expected valid claim route")
		}
		if IsClaimRoute(httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/extra/ownership-claim", nil)) {
			t.Fatal("unexpected extra segment matched claim route")
		}
		if !IsCatalogRoute(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/share-catalog", nil)) {
			t.Fatal("expected valid catalog route")
		}
		if IsCatalogRoute(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/share-catalog", nil)) {
			t.Fatal("unexpected short path matched catalog route")
		}
	})
}
