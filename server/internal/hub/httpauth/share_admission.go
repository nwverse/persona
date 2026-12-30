package httpauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	roleFullGateway               = "full"
	defaultShareManagementTimeout = 3 * time.Second
)

// ErrShareAuthorityUnavailable reports that the hub has no owner-authority store configured.
var ErrShareAuthorityUnavailable = errors.New("owner authority store is not configured")

// ShareFence selects whether gateway owner admission acquires a single-owner
// claim fence or checks sole-owner eligibility after admission.
type ShareFence = shareFence

type shareFence struct {
	SingleOwnerClaim bool
	CheckSoleOwner   bool
}

// ShareRouteRequest describes a gateway machine-route and revocation lookup.
type ShareRouteRequest = shareRouteRequest

type shareRouteRequest struct {
	Machine           string
	Session           string
	ExpectedManager   string
	AllowDerived      bool
	RejectAssistant   bool
	CheckManagerFirst bool
}

// ShareOwnerAuthStore is the gateway owner admission store slice.
type ShareOwnerAuthStore interface {
	OwnerSubjects(ctx context.Context, issuer string) ([]db.OwnerSubject, error)
	AdmitOwner(ctx context.Context, issuer, tokenHash string) (db.OwnerBinding, func(), error)
}

// ShareSingleOwnerFenceStore is the gateway single-owner claim fence slice.
type ShareSingleOwnerFenceStore interface {
	IsSoleOwnerSubject(ctx context.Context, issuer, subject string) (bool, error)
	AdmitOwnerWithSingleOwnerFence(ctx context.Context, issuer, tokenHash string) (db.OwnerBinding, bool, func(), error)
}

// ShareFirstEnrollStore enrolls the first sharing device on a single-owner hub.
type ShareFirstEnrollStore interface {
	AutoEnrollFirstShareDevice(ctx context.Context, issuer, hash, defaultLabel string) (*db.OwnerFirstShareEnrollment, error)
}

// ShareRoutingStore is the gateway share route and authority verification slice.
type ShareRoutingStore interface {
	ShareRouting(ctx context.Context, issuer, machine, manager string) (db.ShareRoute, error)
	ShareManagerByHandle(ctx context.Context, handle []byte) (string, error)
	VerifyShareAuthority(ctx context.Context, manager string, authority devicewire.ShareAuthority) error
}

// ShareGatewayDeps binds gateway share admission, revocation checks, concurrency
// gating, and route resolution to the Hub's stores and live projections.
type ShareGatewayDeps = shareGatewayDeps

type shareGatewayDeps struct {
	HubID              func() string
	IsMember           func() bool
	RequestLang        func(*http.Request) i18n.Lang
	Logf               func(string, ...any)
	Principal          func(context.Context) (id, role, kind string, ok bool)
	OwnerAuth          func() ShareOwnerAuthStore
	SingleOwnerFence   func() ShareSingleOwnerFenceStore
	FirstShareEnroll   func() ShareFirstEnrollStore
	ShareRouting       func() ShareRoutingStore
	IsMachineRevoked   func(wireids.MachineID) bool
	MachineState       func(id string) (exists, derived bool, owner string)
	IsAssistantSession func(machine, session string) bool
	ManagerPresence    func(id string) (connected, capable bool)
	ManagementSlots    chan struct{}
	SlotTimeout        time.Duration
}

// HumanSubmissionDeps binds gateway human-input / owner-answer admission to the Hub.
type HumanSubmissionDeps = humanSubmissionDeps

type humanSubmissionDeps struct {
	HubID             func() string
	IsMember          func() bool
	HasStore          func() bool
	Principal         func(context.Context) (id, role string, ok bool)
	DeviceTokenByHash func(context.Context, string) (*db.DeviceToken, error)
	OwnerAuth         func() ShareOwnerAuthStore
	WithSubmission    func(context.Context, devicewire.Submission) context.Context
	HasSubmission     func(context.Context) bool
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func enrollFirstShareDevice(ctx context.Context, r *http.Request, deps ShareGatewayDeps, isMember bool, hubID, tokenHash string) bool {
	if isMember || deps.FirstShareEnroll == nil || tokenHash == "" {
		return false
	}
	store := deps.FirstShareEnroll()
	if store == nil {
		return false
	}
	lang := i18n.En
	if deps.RequestLang != nil {
		lang = deps.RequestLang(r)
	}
	label := i18n.T(lang, "sharing.default_owner_name")
	res, err := store.AutoEnrollFirstShareDevice(ctx, hubID, tokenHash, label)
	if err != nil {
		if deps.Logf != nil {
			deps.Logf("sharing: first-share enrollment: %v", err)
		}
		return false
	}
	if res == nil {
		return false
	}
	if deps.Logf != nil {
		if res.CreatedSubject {
			deps.Logf("sharing: device %s shared first on this hub; it is now the owner's (audited)", res.Binding.CredentialID)
		} else {
			deps.Logf("sharing: device %s joined the hub's owner on its first share (audited)", res.Binding.CredentialID)
		}
	}
	return true
}

// AdmitShareManagement verifies the owner bearer credential (including live DB
// revocation/withdrawal checks, single-owner claim fence, and audited first-share
// auto-enrollment) while holding one process-level management concurrency slot.
// On success it returns the verified Caller and a release function that drops the
// DB admission before releasing the concurrency slot.
func AdmitShareManagement(
	ctx context.Context,
	r *http.Request,
	deps ShareGatewayDeps,
	fence ShareFence,
) (caller devicewire.Caller, release func(), status int, code, retryAfter string) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 || r.URL.Query().Has("token") {
		return devicewire.Caller{}, nil, http.StatusForbidden, "owner_enrollment_required", ""
	}
	var owners ShareOwnerAuthStore
	if deps.OwnerAuth != nil {
		owners = deps.OwnerAuth()
	}
	if owners == nil {
		return devicewire.Caller{}, nil, http.StatusServiceUnavailable, "authority_unavailable", ""
	}
	if deps.ManagementSlots != nil {
		timeout := deps.SlotTimeout
		if timeout <= 0 {
			timeout = defaultShareManagementTimeout
		}
		timer := time.NewTimer(timeout)
		select {
		case deps.ManagementSlots <- struct{}{}:
			timer.Stop()
		case <-timer.C:
			return devicewire.Caller{}, nil, http.StatusTooManyRequests, "busy", "1"
		case <-ctx.Done():
			timer.Stop()
			return devicewire.Caller{}, nil, http.StatusServiceUnavailable, "authority_unavailable", ""
		}
	}
	releaseSlot := func() {
		if deps.ManagementSlots != nil {
			<-deps.ManagementSlots
		}
	}

	tokenHash := sha256Hex(strings.TrimPrefix(auth, "Bearer "))
	isMember := deps.IsMember != nil && deps.IsMember()
	hubID := ""
	if deps.HubID != nil {
		hubID = deps.HubID()
	}
	var fenceStore ShareSingleOwnerFenceStore
	if deps.SingleOwnerFence != nil {
		fenceStore = deps.SingleOwnerFence()
	}

	var (
		binding   db.OwnerBinding
		dbRelease func()
		err       error
		soleOwner bool
	)
	admit := func() {
		if fence.SingleOwnerClaim && !isMember && fenceStore != nil {
			binding, soleOwner, dbRelease, err = fenceStore.AdmitOwnerWithSingleOwnerFence(ctx, hubID, tokenHash)
			return
		}
		binding, dbRelease, err = owners.AdmitOwner(ctx, hubID, tokenHash)
	}
	admit()
	if errors.Is(err, db.ErrOwnerAdmission) && !isMember {
		enrollFirstShareDevice(ctx, r, deps, isMember, hubID, tokenHash)
		admit()
	}
	if err != nil || binding.Subject == nil || *binding.Subject == "" {
		if dbRelease != nil {
			dbRelease()
		}
		releaseSlot()
		return devicewire.Caller{}, nil, http.StatusForbidden, "owner_enrollment_required", ""
	}
	if fence.CheckSoleOwner && !isMember && fenceStore != nil {
		if ok, checkErr := fenceStore.IsSoleOwnerSubject(ctx, hubID, *binding.Subject); checkErr == nil {
			soleOwner = ok
		}
	}
	c := devicewire.Caller{
		Kind:                 devicewire.CallerKindDevice,
		Issuer:               hubID,
		CredentialID:         devicewire.CredentialID(binding.CredentialID),
		OwnerSubject:         *binding.Subject,
		BindingRevision:      binding.Revision,
		AdmissionID:          devicewire.AdmissionID(rand.Text()),
		SingleOwnerSelfClaim: soleOwner,
	}
	return c, func() {
		if dbRelease != nil {
			dbRelease()
		}
		releaseSlot()
	}, 0, "", ""
}

// AdmitSoleOwnerSiteEditor verifies whether the caller is an ordinary full
// credential of the hub's sole owner (optionally enrolling on first share when
// enroll is true) and returns the verified principal ID for audit attribution.
func AdmitSoleOwnerSiteEditor(
	ctx context.Context,
	r *http.Request,
	deps ShareGatewayDeps,
	enroll bool,
) (principalID string, ok bool, reason string) {
	if deps.Principal == nil {
		return "", false, "needs_admin"
	}
	pid, role, kind, _ := deps.Principal(r.Context())
	if role != roleFullGateway {
		return "", false, "needs_admin"
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 {
		return "", false, "needs_admin"
	}
	hash := sha256Hex(strings.TrimPrefix(auth, "Bearer "))
	var owners ShareOwnerAuthStore
	if deps.OwnerAuth != nil {
		owners = deps.OwnerAuth()
	}
	var fence ShareSingleOwnerFenceStore
	if deps.SingleOwnerFence != nil {
		fence = deps.SingleOwnerFence()
	}
	if owners == nil || fence == nil {
		return "", false, "unavailable"
	}
	hubID := ""
	if deps.HubID != nil {
		hubID = deps.HubID()
	}
	subjects, err := owners.OwnerSubjects(ctx, hubID)
	if err != nil {
		return "", false, "unavailable"
	}
	if len(subjects) > 1 {
		return "", false, "needs_admin"
	}
	isMember := deps.IsMember != nil && deps.IsMember()
	binding, release, err := owners.AdmitOwner(ctx, hubID, hash)
	if err != nil && enroll && enrollFirstShareDevice(ctx, r, deps, isMember, hubID, hash) {
		binding, release, err = owners.AdmitOwner(ctx, hubID, hash)
	}
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) && !enroll && pid != "" && db.OrdinaryOwnerCredential(role, kind) {
			return pid, true, ""
		}
		return "", false, "needs_admin"
	}
	if release != nil {
		defer release()
	}
	if binding.Subject == nil {
		return "", false, "needs_admin"
	}
	sole, err := fence.IsSoleOwnerSubject(ctx, hubID, *binding.Subject)
	if err != nil || !sole {
		return "", false, "needs_admin"
	}
	return pid, true, ""
}

// ShareOwnerSubjectLabels returns the hub's owner subject -> label map or
// ErrShareAuthorityUnavailable when no owner-authority store is configured.
func ShareOwnerSubjectLabels(ctx context.Context, deps ShareGatewayDeps) (map[string]string, error) {
	var auth ShareOwnerAuthStore
	if deps.OwnerAuth != nil {
		auth = deps.OwnerAuth()
	}
	if auth == nil {
		return nil, ErrShareAuthorityUnavailable
	}
	issuer := ""
	if deps.HubID != nil {
		issuer = deps.HubID()
	}
	if issuer == "" {
		return map[string]string{}, nil
	}
	subs, err := auth.OwnerSubjects(ctx, issuer)
	if err != nil {
		return nil, err
	}
	labels := make(map[string]string, len(subs))
	for _, s := range subs {
		labels[s.Subject] = s.Label
	}
	return labels, nil
}

// ResolveMachineShareRoute enforces live machine revocation, machine ownership,
// derived-machine policy, and share route authority resolution before any share
// request is relayed to a manager.
func ResolveMachineShareRoute(ctx context.Context, deps ShareGatewayDeps, req ShareRouteRequest) (string, *devicewire.ShareAuthority, int, string) {
	if deps.IsMachineRevoked != nil && deps.IsMachineRevoked(wireids.MachineID(req.Machine)) {
		return "", nil, http.StatusForbidden, "machine_revoked"
	}
	var exists, derived bool
	var owner string
	if deps.MachineState != nil {
		exists, derived, owner = deps.MachineState(req.Machine)
	}
	if !exists || (req.ExpectedManager != "" && owner != req.ExpectedManager) {
		return "", nil, http.StatusConflict, "authority_unavailable"
	}
	if derived {
		if !req.AllowDerived {
			return "", nil, http.StatusConflict, "mesh_machine_unsupported"
		}
		return owner, nil, 0, ""
	}
	if req.RejectAssistant && deps.IsAssistantSession != nil && deps.IsAssistantSession(req.Machine, req.Session) {
		return "", nil, http.StatusConflict, "source_unsupported"
	}
	if req.CheckManagerFirst {
		connected, capable := false, false
		if deps.ManagerPresence != nil {
			connected, capable = deps.ManagerPresence(owner)
		}
		if !connected {
			return "", nil, http.StatusServiceUnavailable, "authority_unavailable"
		}
		if !capable {
			return "", nil, http.StatusConflict, "manager_unsupported"
		}
	}
	var store ShareRoutingStore
	if deps.ShareRouting != nil {
		store = deps.ShareRouting()
	}
	if store == nil {
		return "", nil, http.StatusServiceUnavailable, "authority_unavailable"
	}
	hubID := ""
	if deps.HubID != nil {
		hubID = deps.HubID()
	}
	route, err := store.ShareRouting(ctx, hubID, req.Machine, owner)
	if err != nil {
		return "", nil, http.StatusConflict, "authority_unavailable"
	}
	auth := route.Authority
	return owner, &auth, 0, ""
}

// VerifyShareResponseAuthority verifies a manager's returned ShareAuthority
// against live machine revocation, current machine ownership, expected route
// authority, and persisted share-routing authority.
func VerifyShareResponseAuthority(ctx context.Context, deps ShareGatewayDeps, managerID string, expected *devicewire.ShareAuthority, got devicewire.ShareAuthority) bool {
	if deps.IsMachineRevoked != nil && deps.IsMachineRevoked(wireids.MachineID(got.Machine)) {
		return false
	}
	var store ShareRoutingStore
	if deps.ShareRouting != nil {
		store = deps.ShareRouting()
	}
	if store == nil {
		return false
	}
	var owner string
	if deps.MachineState != nil {
		_, _, owner = deps.MachineState(got.Machine)
	}
	if owner != managerID {
		return false
	}
	if expected != nil && *expected != got {
		return false
	}
	return store.VerifyShareAuthority(ctx, managerID, got) == nil
}

// ResolvePublicShareManager resolves a 16-byte public share routing handle to a
// sharing-capable manager ID.
func ResolvePublicShareManager(ctx context.Context, deps ShareGatewayDeps, handle []byte) (string, bool) {
	var store ShareRoutingStore
	if deps.ShareRouting != nil {
		store = deps.ShareRouting()
	}
	if store == nil {
		return "", false
	}
	id, err := store.ShareManagerByHandle(ctx, handle)
	if err != nil {
		return "", false
	}
	if deps.ManagerPresence == nil {
		return "", false
	}
	_, capable := deps.ManagerPresence(id)
	if !capable {
		return "", false
	}
	return id, true
}

// CaptureHumanSubmission verifies the caller's full-device bearer credential
// against the gateway token store and attaches a trusted human-input submission
// and verified device Caller to the request context.
func CaptureHumanSubmission(r *http.Request, text string, deps HumanSubmissionDeps) *http.Request {
	if deps.Principal == nil || deps.HasStore == nil || !deps.HasStore() || (deps.IsMember != nil && deps.IsMember()) {
		return r
	}
	id, role, ok := deps.Principal(r.Context())
	if !ok || id == "" || role != roleFullGateway {
		return r
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 {
		return r
	}
	if deps.DeviceTokenByHash == nil {
		return r
	}
	hash := sha256Hex(strings.TrimPrefix(auth, "Bearer "))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	token, err := deps.DeviceTokenByHash(ctx, hash)
	if err != nil || token == nil || token.ID != id || token.Role != roleFullGateway || token.Kind == "link" {
		return r
	}
	hubID := ""
	if deps.HubID != nil {
		hubID = deps.HubID()
	}
	caller := devicewire.Caller{
		Kind:         devicewire.CallerKindDevice,
		Issuer:       hubID,
		CredentialID: devicewire.CredentialID(token.ID),
		AdmissionID:  devicewire.AdmissionID(rand.Text()),
	}
	if deps.OwnerAuth != nil {
		if s := deps.OwnerAuth(); s != nil {
			if binding, release, err := s.AdmitOwner(ctx, hubID, hash); err == nil {
				if binding.Subject != nil {
					caller.OwnerSubject = *binding.Subject
				}
				caller.BindingRevision = binding.Revision
				if release != nil {
					release()
				}
			}
		}
	}
	out := devicewire.WithCaller(r.Context(), caller)
	if deps.WithSubmission != nil {
		submission := devicewire.Submission{
			ID:           devicewire.SubmissionID(rand.Text()),
			Kind:         devicewire.SubmissionKindHumanInput,
			OriginalText: text,
		}
		out = deps.WithSubmission(out, submission)
	}
	return r.WithContext(out)
}

// CaptureOwnerAnswer reuses full-device admission without carrying a human
// message submission, marking the request context with OwnerAnswer.
func CaptureOwnerAnswer(r *http.Request, deps HumanSubmissionDeps) *http.Request {
	admitted := CaptureHumanSubmission(r, "", deps)
	if deps.HasSubmission != nil && deps.HasSubmission(admitted.Context()) {
		ctx := devicewire.WithCaller(r.Context(), devicewire.CallerOf(admitted.Context()))
		return r.WithContext(devicewire.WithOwnerAnswer(ctx))
	}
	return r
}
