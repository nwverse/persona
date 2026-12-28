package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeShareOwnerAuth struct {
	mu           sync.Mutex
	subjects     []db.OwnerSubject
	subjectsErr  error
	bindings     map[string]db.OwnerBinding
	admitErr     map[string]error
	soleOwner    bool
	soleOwnerErr error
	activeHeld   atomic.Int32
	enrollCalls  atomic.Int32
	enrollResult *db.OwnerFirstShareEnrollment
	enrollErr    error
}

func (f *fakeShareOwnerAuth) OwnerSubjects(_ context.Context, _ string) ([]db.OwnerSubject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subjectsErr != nil {
		return nil, f.subjectsErr
	}
	return append([]db.OwnerSubject(nil), f.subjects...), nil
}

func (f *fakeShareOwnerAuth) AdmitOwner(_ context.Context, _, tokenHash string) (db.OwnerBinding, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.admitErr[tokenHash]; ok {
		return db.OwnerBinding{}, nil, err
	}
	b, ok := f.bindings[tokenHash]
	if !ok {
		return db.OwnerBinding{}, nil, db.ErrOwnerAdmission
	}
	f.activeHeld.Add(1)
	return b, func() { f.activeHeld.Add(-1) }, nil
}

func (f *fakeShareOwnerAuth) IsSoleOwnerSubject(_ context.Context, _, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.soleOwner, f.soleOwnerErr
}

func (f *fakeShareOwnerAuth) AdmitOwnerWithSingleOwnerFence(ctx context.Context, issuer, tokenHash string) (db.OwnerBinding, bool, func(), error) {
	b, rel, err := f.AdmitOwner(ctx, issuer, tokenHash)
	if err != nil {
		return db.OwnerBinding{}, false, nil, err
	}
	f.mu.Lock()
	sole := f.soleOwner
	f.mu.Unlock()
	return b, sole, rel, nil
}

func (f *fakeShareOwnerAuth) AutoEnrollFirstShareDevice(_ context.Context, _, hash, _ string) (*db.OwnerFirstShareEnrollment, error) {
	f.enrollCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enrollErr != nil {
		return nil, f.enrollErr
	}
	if f.enrollResult != nil {
		if f.bindings == nil {
			f.bindings = map[string]db.OwnerBinding{}
		}
		f.bindings[hash] = f.enrollResult.Binding
	}
	return f.enrollResult, nil
}

type fakeShareRoutingStore struct {
	routeCalls  atomic.Int32
	routes      map[string]db.ShareRoute
	handleToMgr map[string]string
	verifyErr   error
}

func (f *fakeShareRoutingStore) ShareRouting(_ context.Context, issuer, machine, manager string) (db.ShareRoute, error) {
	f.routeCalls.Add(1)
	r, ok := f.routes[machine]
	if !ok || r.Authority.Issuer != issuer || r.Manager != manager {
		return db.ShareRoute{}, errors.New("route missing")
	}
	return r, nil
}

func (f *fakeShareRoutingStore) ShareManagerByHandle(_ context.Context, handle []byte) (string, error) {
	mgr, ok := f.handleToMgr[string(handle)]
	if !ok {
		return "", errors.New("unknown handle")
	}
	return mgr, nil
}

func (f *fakeShareRoutingStore) VerifyShareAuthority(_ context.Context, _ string, _ devicewire.ShareAuthority) error {
	return f.verifyErr
}

func TestAdmitShareManagementRefusalRevocationAndSlotLimits(t *testing.T) {
	sub := "owner-1"
	validTok := "tok-valid-owner"
	revokedTok := "tok-revoked-owner"
	hashValid := sha256Hex(validTok)
	hashRevoked := sha256Hex(revokedTok)

	auth := &fakeShareOwnerAuth{
		subjects: []db.OwnerSubject{{Subject: sub, Label: "Owner"}},
		bindings: map[string]db.OwnerBinding{
			hashValid: {CredentialID: "cred-1", Subject: &sub, Revision: 3},
		},
		admitErr: map[string]error{
			hashRevoked: db.ErrOwnerAdmission,
		},
		soleOwner: true,
	}
	slots := make(chan struct{}, 2)
	deps := ShareGatewayDeps{
		HubID:            func() string { return "hub-1" },
		IsMember:         func() bool { return false },
		RequestLang:      func(*http.Request) i18n.Lang { return i18n.En },
		OwnerAuth:        func() ShareOwnerAuthStore { return auth },
		SingleOwnerFence: func() ShareSingleOwnerFenceStore { return auth },
		FirstShareEnroll: func() ShareFirstEnrollStore { return auth },
		ManagementSlots:  slots,
		SlotTimeout:      25 * time.Millisecond,
	}

	t.Run("rejects missing, malformed, duplicate, or query-param credentials", func(t *testing.T) {
		cases := []struct {
			name string
			req  func() *http.Request
		}{
			{"missing header", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil) }},
			{"non-bearer scheme", func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
				r.Header.Set("Authorization", "Basic abc")
				return r
			}},
			{"duplicate authorization header", func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
				r.Header.Add("Authorization", "Bearer "+validTok)
				r.Header.Add("Authorization", "Bearer "+validTok)
				return r
			}},
			{"query token rejected", func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares?token=leaked", nil)
				r.Header.Set("Authorization", "Bearer "+validTok)
				return r
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, rel, status, code, _ := AdmitShareManagement(context.Background(), tc.req(), deps, ShareFence{})
				if rel != nil || status != http.StatusForbidden || code != "owner_enrollment_required" {
					t.Fatalf("got (rel=%v, status=%d, code=%q), want 403 owner_enrollment_required", rel != nil, status, code)
				}
				if len(slots) != 0 {
					t.Fatalf("slot leaked on header rejection: len=%d", len(slots))
				}
			})
		}
	})

	t.Run("missing owner auth store returns 503", func(t *testing.T) {
		noStore := deps
		noStore.OwnerAuth = func() ShareOwnerAuthStore { return nil }
		r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
		r.Header.Set("Authorization", "Bearer "+validTok)
		_, rel, status, code, _ := AdmitShareManagement(context.Background(), r, noStore, ShareFence{})
		if rel != nil || status != http.StatusServiceUnavailable || code != "authority_unavailable" {
			t.Fatalf("got (status=%d, code=%q), want 503 authority_unavailable", status, code)
		}
	})

	t.Run("revoked or withdrawn credential fails closed and releases concurrency slot", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
		r.Header.Set("Authorization", "Bearer "+revokedTok)
		_, rel, status, code, _ := AdmitShareManagement(context.Background(), r, deps, ShareFence{SingleOwnerClaim: true})
		if rel != nil || status != http.StatusForbidden || code != "owner_enrollment_required" {
			t.Fatalf("got (status=%d, code=%q), want 403 owner_enrollment_required", status, code)
		}
		if len(slots) != 0 {
			t.Fatalf("management slot leaked after revoked admission: len=%d", len(slots))
		}
	})

	t.Run("live revocation immediately blocks previously valid credential", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
		r.Header.Set("Authorization", "Bearer "+validTok)
		caller, rel, status, code, _ := AdmitShareManagement(context.Background(), r, deps, ShareFence{SingleOwnerClaim: true})
		if code != "" || status != 0 || rel == nil {
			t.Fatalf("initial admission failed: status=%d code=%q", status, code)
		}
		if caller.OwnerSubject != sub || caller.CredentialID != "cred-1" || !caller.SingleOwnerSelfClaim {
			t.Fatalf("unexpected caller: %+v", caller)
		}
		rel()
		if len(slots) != 0 || auth.activeHeld.Load() != 0 {
			t.Fatalf("release did not clean up: slots=%d active=%d", len(slots), auth.activeHeld.Load())
		}

		auth.mu.Lock()
		delete(auth.bindings, hashValid)
		auth.mu.Unlock()
		defer func() {
			auth.mu.Lock()
			auth.bindings[hashValid] = db.OwnerBinding{CredentialID: "cred-1", Subject: &sub, Revision: 3}
			auth.mu.Unlock()
		}()
		_, rel2, status2, code2, _ := AdmitShareManagement(context.Background(), r, deps, ShareFence{})
		if rel2 != nil || status2 != http.StatusForbidden || code2 != "owner_enrollment_required" {
			t.Fatalf("revoked credential was still admitted: status=%d code=%q", status2, code2)
		}
		if len(slots) != 0 {
			t.Fatalf("slot leaked after live revocation: len=%d", len(slots))
		}
	})

	t.Run("process-level concurrency cap returns 429 busy and cancelled context returns 503", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
		r.Header.Set("Authorization", "Bearer "+validTok)
		_, rel1, _, code1, _ := AdmitShareManagement(context.Background(), r, deps, ShareFence{})
		_, rel2, _, code2, _ := AdmitShareManagement(context.Background(), r, deps, ShareFence{})
		if code1 != "" || code2 != "" || len(slots) != 2 {
			t.Fatalf("expected 2 slots held, got code1=%q code2=%q len=%d", code1, code2, len(slots))
		}
		defer rel1()
		defer rel2()

		_, rel3, status3, code3, retryAfter := AdmitShareManagement(context.Background(), r, deps, ShareFence{})
		if rel3 != nil || status3 != http.StatusTooManyRequests || code3 != "busy" || retryAfter != "1" {
			t.Fatalf("got (status=%d, code=%q, retry=%q), want 429 busy Retry-After=1", status3, code3, retryAfter)
		}

		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, rel4, status4, code4, _ := AdmitShareManagement(cancelCtx, r, deps, ShareFence{})
		if rel4 != nil || status4 != http.StatusServiceUnavailable || code4 != "authority_unavailable" {
			t.Fatalf("got (status=%d, code=%q), want 503 authority_unavailable on cancelled ctx", status4, code4)
		}
	})

	t.Run("first-share enrollment succeeds on primary hub but never on member hub", func(t *testing.T) {
		firstTok := "tok-first-share"
		subNew := "owner-new"
		auth.mu.Lock()
		auth.enrollResult = &db.OwnerFirstShareEnrollment{
			CreatedSubject: true,
			Binding:        db.OwnerBinding{CredentialID: "cred-first", Subject: &subNew, Revision: 1},
		}
		auth.mu.Unlock()
		defer func() {
			auth.mu.Lock()
			auth.enrollResult = nil
			delete(auth.bindings, sha256Hex(firstTok))
			auth.mu.Unlock()
		}()

		memberDeps := deps
		memberDeps.IsMember = func() bool { return true }
		r := httptest.NewRequest(http.MethodPost, "/api/v1/agent-shares", nil)
		r.Header.Set("Authorization", "Bearer "+firstTok)
		before := auth.enrollCalls.Load()
		_, relM, statusM, codeM, _ := AdmitShareManagement(context.Background(), r, memberDeps, ShareFence{SingleOwnerClaim: true})
		if relM != nil || statusM != http.StatusForbidden || codeM != "owner_enrollment_required" || auth.enrollCalls.Load() != before {
			t.Fatalf("member hub must not auto-enroll: status=%d code=%q enrollCalls=%d", statusM, codeM, auth.enrollCalls.Load()-before)
		}

		caller, relP, statusP, codeP, _ := AdmitShareManagement(context.Background(), r, deps, ShareFence{SingleOwnerClaim: true})
		if codeP != "" || statusP != 0 || relP == nil || caller.OwnerSubject != subNew {
			t.Fatalf("primary first-share enrollment failed: status=%d code=%q caller=%+v", statusP, codeP, caller)
		}
		relP()
	})
}

func TestGatewayShareRoutingRevocationAndAuthorityVerification(t *testing.T) {
	routeAuth := devicewire.ShareAuthority{Issuer: "hub-1", Machine: "box-1", Generation: "gen-1"}
	routing := &fakeShareRoutingStore{
		routes: map[string]db.ShareRoute{
			"box-1": {Manager: "mgr-1", Authority: routeAuth},
			"rev-1": {Manager: "mgr-1", Authority: devicewire.ShareAuthority{Issuer: "hub-1", Machine: "rev-1", Generation: "gen-rev"}},
		},
		handleToMgr: map[string]string{"handle-1": "mgr-1", "handle-incapable": "mgr-old"},
	}
	revoked := map[wireids.MachineID]bool{"rev-1": true}
	deps := ShareGatewayDeps{
		HubID:            func() string { return "hub-1" },
		ShareRouting:     func() ShareRoutingStore { return routing },
		IsMachineRevoked: func(id wireids.MachineID) bool { return revoked[id] },
		MachineState: func(id string) (bool, bool, string) {
			switch id {
			case "box-1", "rev-1":
				return true, false, "mgr-1"
			case "mesh-1":
				return true, true, "mgr-1"
			default:
				return false, false, ""
			}
		},
		IsAssistantSession: func(machine, session string) bool { return machine == "box-1" && session == "asst-1" },
		ManagerPresence: func(id string) (bool, bool) {
			if id == "mgr-1" {
				return true, true
			}
			return true, false
		},
	}

	// Revoked machine must fail with 403 machine_revoked BEFORE calling ShareRouting.
	if _, _, status, code := ResolveMachineShareRoute(context.Background(), deps, ShareRouteRequest{
		Machine:         "rev-1",
		ExpectedManager: "mgr-1",
	}); status != http.StatusForbidden || code != "machine_revoked" || routing.routeCalls.Load() != 0 {
		t.Fatalf("revoked machine check failed: status=%d code=%q routeCalls=%d", status, code, routing.routeCalls.Load())
	}

	// Derived machine refused on claim/admin path (AllowDerived=false) and allowed without authority on non-claim path.
	if _, _, status, code := ResolveMachineShareRoute(context.Background(), deps, ShareRouteRequest{
		Machine:         "mesh-1",
		ExpectedManager: "mgr-1",
		AllowDerived:    false,
	}); status != http.StatusConflict || code != "mesh_machine_unsupported" {
		t.Fatalf("derived machine refusal: status=%d code=%q", status, code)
	}
	if mgr, auth, status, code := ResolveMachineShareRoute(context.Background(), deps, ShareRouteRequest{
		Machine:         "mesh-1",
		ExpectedManager: "mgr-1",
		AllowDerived:    true,
	}); status != 0 || code != "" || mgr != "mgr-1" || auth != nil {
		t.Fatalf("derived machine non-claim: mgr=%q auth=%v status=%d code=%q", mgr, auth, status, code)
	}

	// Assistant session rejected on claim path before ShareRouting.
	if _, _, status, code := ResolveMachineShareRoute(context.Background(), deps, ShareRouteRequest{
		Machine:         "box-1",
		Session:         "asst-1",
		ExpectedManager: "mgr-1",
		RejectAssistant: true,
	}); status != http.StatusConflict || code != "source_unsupported" || routing.routeCalls.Load() != 0 {
		t.Fatalf("assistant session refusal: status=%d code=%q routeCalls=%d", status, code, routing.routeCalls.Load())
	}

	// Valid machine returns verified route authority.
	mgr, auth, status, code := ResolveMachineShareRoute(context.Background(), deps, ShareRouteRequest{
		Machine:         "box-1",
		ExpectedManager: "mgr-1",
	})
	if status != 0 || code != "" || mgr != "mgr-1" || auth == nil || *auth != routeAuth {
		t.Fatalf("valid route failed: mgr=%q auth=%v status=%d code=%q", mgr, auth, status, code)
	}

	// VerifyShareResponseAuthority enforces live revocation even when the store returns nil.
	if !VerifyShareResponseAuthority(context.Background(), deps, "mgr-1", &routeAuth, routeAuth) {
		t.Fatal("valid response authority rejected")
	}
	revoked["box-1"] = true
	if VerifyShareResponseAuthority(context.Background(), deps, "mgr-1", &routeAuth, routeAuth) {
		t.Fatal("revoked machine response authority was accepted")
	}
	delete(revoked, "box-1")
	if VerifyShareResponseAuthority(context.Background(), deps, "mgr-1", &routeAuth, devicewire.ShareAuthority{Issuer: "hub-1", Machine: "box-1", Generation: "stale"}) {
		t.Fatal("mismatched generation authority was accepted")
	}

	// ResolvePublicShareManager rejects incapable managers and unknown handles.
	if got, ok := ResolvePublicShareManager(context.Background(), deps, []byte("handle-1")); !ok || got != "mgr-1" {
		t.Fatalf("capable handle failed: got=%q ok=%v", got, ok)
	}
	if _, ok := ResolvePublicShareManager(context.Background(), deps, []byte("handle-incapable")); ok {
		t.Fatal("incapable manager handle was accepted")
	}
	if _, ok := ResolvePublicShareManager(context.Background(), deps, []byte("missing")); ok {
		t.Fatal("unknown handle was accepted")
	}
}

func TestAdmitSoleOwnerSiteEditorBoundaries(t *testing.T) {
	sub := "owner-1"
	tok := "tok-site-editor"
	auth := &fakeShareOwnerAuth{
		subjects: []db.OwnerSubject{{Subject: sub, Label: "Owner"}},
		bindings: map[string]db.OwnerBinding{
			sha256Hex(tok): {CredentialID: "cred-1", Subject: &sub, Revision: 1},
		},
		soleOwner: true,
	}
	baseDeps := ShareGatewayDeps{
		HubID:            func() string { return "hub-1" },
		IsMember:         func() bool { return false },
		RequestLang:      func(*http.Request) i18n.Lang { return i18n.En },
		Principal:        func(context.Context) (string, string, string, bool) { return "cred-1", "full", "web", true },
		OwnerAuth:        func() ShareOwnerAuthStore { return auth },
		SingleOwnerFence: func() ShareSingleOwnerFenceStore { return auth },
		FirstShareEnroll: func() ShareFirstEnrollStore { return auth },
	}

	req := func(bearer string) *http.Request {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/sharing/site", nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		return r
	}

	if pid, ok, reason := AdmitSoleOwnerSiteEditor(context.Background(), req(tok), baseDeps, false); !ok || reason != "" || pid != "cred-1" {
		t.Fatalf("sole owner should be admitted: pid=%q ok=%v reason=%q", pid, ok, reason)
	}

	readOnly := baseDeps
	readOnly.Principal = func(context.Context) (string, string, string, bool) { return "cred-ro", "readonly", "web", true }
	if _, ok, reason := AdmitSoleOwnerSiteEditor(context.Background(), req(tok), readOnly, false); ok || reason != "needs_admin" {
		t.Fatalf("readonly role must need admin: ok=%v reason=%q", ok, reason)
	}

	auth.mu.Lock()
	auth.subjects = []db.OwnerSubject{{Subject: "owner-1"}, {Subject: "owner-2"}}
	auth.mu.Unlock()
	if _, ok, reason := AdmitSoleOwnerSiteEditor(context.Background(), req(tok), baseDeps, true); ok || reason != "needs_admin" {
		t.Fatalf("multi-owner hub must need admin: ok=%v reason=%q", ok, reason)
	}

	auth.mu.Lock()
	auth.subjectsErr = errors.New("db down")
	auth.mu.Unlock()
	if _, ok, reason := AdmitSoleOwnerSiteEditor(context.Background(), req(tok), baseDeps, false); ok || reason != "unavailable" {
		t.Fatalf("store error must fail closed as unavailable: ok=%v reason=%q", ok, reason)
	}
}

func TestCaptureHumanSubmissionAndOwnerAnswerRejectInvalidCredentials(t *testing.T) {
	sub := "owner-1"
	tok := "tok-human"
	hash := sha256Hex(tok)
	auth := &fakeShareOwnerAuth{
		bindings: map[string]db.OwnerBinding{
			hash: {CredentialID: "dev-1", Subject: &sub, Revision: 2},
		},
	}
	type subKey struct{}
	deps := HumanSubmissionDeps{
		HubID:     func() string { return "hub-1" },
		IsMember:  func() bool { return false },
		HasStore:  func() bool { return true },
		Principal: func(context.Context) (string, string, bool) { return "dev-1", "full", true },
		DeviceTokenByHash: func(_ context.Context, h string) (*db.DeviceToken, error) {
			if h == hash {
				return &db.DeviceToken{ID: "dev-1", Role: "full", Kind: "phone"}, nil
			}
			return nil, nil
		},
		OwnerAuth: func() ShareOwnerAuthStore { return auth },
		WithSubmission: func(ctx context.Context, s devicewire.Submission) context.Context {
			return context.WithValue(ctx, subKey{}, s)
		},
		HasSubmission: func(ctx context.Context) bool {
			_, ok := ctx.Value(subKey{}).(devicewire.Submission)
			return ok
		},
	}

	r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m/s/send", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	out := CaptureHumanSubmission(r, "hello", deps)
	caller := devicewire.CallerOf(out.Context())
	if caller.Kind != devicewire.CallerKindDevice || caller.OwnerSubject != sub || !deps.HasSubmission(out.Context()) {
		t.Fatalf("valid device not admitted: caller=%+v hasSub=%v", caller, deps.HasSubmission(out.Context()))
	}

	ans := CaptureOwnerAnswer(r, deps)
	if !devicewire.IsOwnerAnswer(ans.Context()) || deps.HasSubmission(ans.Context()) {
		t.Fatalf("owner answer context mismatch: isOwner=%v hasSub=%v", devicewire.IsOwnerAnswer(ans.Context()), deps.HasSubmission(ans.Context()))
	}

	rRevoked := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m/s/send", nil)
	rRevoked.Header.Set("Authorization", "Bearer revoked-token")
	outRevoked := CaptureHumanSubmission(rRevoked, "hello", deps)
	if devicewire.CallerOf(outRevoked.Context()).Kind != "" || deps.HasSubmission(outRevoked.Context()) {
		t.Fatal("revoked bearer token attached caller/submission")
	}

	linkDeps := deps
	linkDeps.DeviceTokenByHash = func(context.Context, string) (*db.DeviceToken, error) {
		return &db.DeviceToken{ID: "dev-1", Role: "full", Kind: "link"}, nil
	}
	outLink := CaptureHumanSubmission(r, "hello", linkDeps)
	if devicewire.CallerOf(outLink.Context()).Kind != "" || deps.HasSubmission(outLink.Context()) {
		t.Fatal("link-kind credential must not be admitted as human submission")
	}
}
