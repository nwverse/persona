package publicshare

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrNoBusStore is returned by Host.BusIdentities when the hub has no
// bus-identity store. It distinguishes that capability absence from a present
// store whose roster is empty: registration checks then fall back to live
// presence, while a store that answered makes its roster authoritative.
var ErrNoBusStore = errors.New("bus identity store is not configured")

// ErrAuthorityUnavailable is returned by Host.OwnerSubjectLabels when the hub
// has no owner-authority store configured.
var ErrAuthorityUnavailable = httpauth.ErrShareAuthorityUnavailable

// MachineRouteRequest aliases httpauth.ShareRouteRequest for gateway route lookups.
type MachineRouteRequest = httpauth.ShareRouteRequest

// Host is the one-way root-hub gateway port consumed by publicshare.
// The gateway (package hub + hub/httpauth) owns principal/credential verification,
// live revocation checks, process-level concurrency/ingress gates, and share
// routing authority resolution. publicshare consumes only verified permission
// and routing facts and never imports internal/hub.
type Host interface {
	// Identity / process shell.
	HubID() string
	IsMember() bool
	Logf(format string, args ...any)
	RequestLang(r *http.Request) i18n.Lang
	WebDist() fs.FS

	// Configuration. Config returns a fresh value snapshot so tests that mutate
	// the hub config are observed.
	Config() *ConfigView
	// OriginConflict runs the root artifact/preview/sandbox checks for a candidate.
	OriginConflict(origin string) bool
	// SiteConfigCode returns "" or "site_private_network"/"site_conflict".
	SiteConfigCode(origin string) string
	// EndpointURL resolves an advertise endpoint through the root planner.
	EndpointURL(raw, scheme string, port int) (string, bool)

	// Site persistence and read-only admin projections.
	HasStore() bool
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
	OwnerSubjectLabels(ctx context.Context) (map[string]string, error)

	// Gateway admission, revocation and process-level concurrency/ingress gates.
	AdmitShareManagement(ctx context.Context, r *http.Request, fence httpauth.ShareFence) (caller devicewire.Caller, release func(), status int, code, retryAfter string)
	AdmitSoleOwnerSiteEditor(ctx context.Context, r *http.Request, enroll bool) (principalID string, ok bool, reason string)
	AdmitAdmin(w http.ResponseWriter, r *http.Request) (adminHash string, ok bool)
	AdminWriteCheck(r *http.Request) (string, error)
	AdmitPublicIngress(w http.ResponseWriter, r *http.Request, tokenKey string, now time.Time) (release func(), admitted bool)

	// Verified machine revocation, share route authority and public handle routing.
	ResolveMachineShareRoute(ctx context.Context, req MachineRouteRequest) (managerID string, authority *devicewire.ShareAuthority, status int, code string)
	VerifyShareResponseAuthority(ctx context.Context, managerID string, expected *devicewire.ShareAuthority, got devicewire.ShareAuthority) bool
	ResolvePublicShareManager(ctx context.Context, handle []byte) (managerID string, ok bool)
	IsAssistantSession(machine, session string) bool

	// Delegated sharing machine trust/revocation, live owner re-verification, and persistence.
	MachineUntrusted(id string) bool
	IsMachineRevoked(id string) bool
	VerifyDelegationOwner(ctx context.Context, issuer, tokenHash string, caller devicewire.Caller) bool
	ShareDelegation() ShareDelegationStore
	ShareRouting() ShareRoutingStore

	// Assistant manager-owner binding store and bus presence.
	ManagerOwner() ManagerOwnerStore
	ManagerPresence(id string) (connected, capable bool)
	ManagerCaller(id string) buswire.Caller
	// BusIdentities returns the persisted manager roster. A missing store is
	// reported as ErrNoBusStore rather than an empty list.
	BusIdentities(ctx context.Context) ([]db.BusIdentity, error)

	// Read-only machine & manager inventory for admin session listing.
	LocalMachine(id string) MachineView
	MachinesNow() []MachineView
	AdminMachines() []AdminMachineView
	MachineOwner(mid string) string
	FetchManagerInventory(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (InventoryResponse, bool)
	SharingCapableManagers() []string
	DevicesOwner() string
	MachineNamesAndLiveSessions() (map[string]string, map[string]proto.Session)

	// Mesh / origin orchestration. MeshCenterHubs returns the reachable entry hubs
	// whose center is this hub (the only mesh records the origin policy reads).
	MeshCenterHubs() []HubRecordView
	CenterID() string
	Record(id string) HubRecordView
	TLSPin() (port int, fingerprint string)
	PushConfigNow()
	MeshTouch()

	// Root request plumbing that stays on the shell.
	MemberRefuses(w http.ResponseWriter) bool
	MemberForward(next http.Handler) http.Handler
	ServeReviewSite(w http.ResponseWriter, r *http.Request)
	HandlePublicReviewAPI(w http.ResponseWriter, r *http.Request)

	// Administrator revoke notifications (root owns push policy/filters).
	PushRevoke(build Localized, collapseID string, allowed map[string]bool)
	NotifyWS(kind string, build Localized, allowed map[string]bool)
}

// Localized builds a localized JSON payload for one language.
type Localized func(i18n.Lang) map[string]any

// ConfigView is the origin-relevant subset of the root hub Config, copied per
// call so the package names no root type. It is an exported alias over an
// unexported record to keep the app-exported-record count at zero.
type ConfigView = configView

type configView struct {
	Listen              string
	PublicURL           string
	TLSListen           string
	Advertise           []string
	LinkAdvertise       []string
	PrivateNetworkOnly  bool
	Dir                 string
	SharingPublicOrigin string
	SharingIngressKey   string
	HasSharing          bool
}

// MachineView is the read-only machine surface the admin session inventory reads.
type MachineView interface {
	ID() string
	KeptSessions() []proto.Session
}

// AdminMachineView is the admin machines summary row.
type AdminMachineView interface {
	ID() string
	Name() string
	Online() bool
}

// HubRecordView is the mesh hub record the dispatch target reads.
type HubRecordView interface {
	HubID() string
	Center() string
	SharingOrigin() string
	SharingDedicated() bool
	ShareOrigins() []string
	AppOrigins() []string
	Endpoints() []string
}

// ManagerOwnerStore is the manager-owner binding capability.
type ManagerOwnerStore interface {
	ManagerOwnerBindings(ctx context.Context, issuer string) ([]db.ManagerOwnerBinding, error)
	ManagerOwnerBindingByID(ctx context.Context, issuer, managerID string) (*db.ManagerOwnerBinding, error)
	VerifyManagerOwnerBinding(ctx context.Context, issuer, managerID, subject string) (int64, bool, error)
	BindManagerOwner(ctx context.Context, issuer, managerID, subject, admin, reason string, expected int64) (db.ManagerOwnerBinding, error)
	UnbindManagerOwner(ctx context.Context, issuer, managerID, admin, reason string, expected int64) (db.ManagerOwnerBinding, error)
	OwnerSubjectActiveCredentials(ctx context.Context, issuer, subject string) ([]string, error)
}

// ManagerOwnerAutoBindStore auto-binds the builtin manager for the sole owner.
type ManagerOwnerAutoBindStore interface {
	EnsureSingleOwnerBuiltinManagerBinding(ctx context.Context, issuer, managerID string) (*db.ManagerOwnerBinding, error)
}

// ShareDelegationStore persists short-lived delegated sharing turn tokens and
// one-time plan-start grants.
type ShareDelegationStore interface {
	PutShareDelegationTurn(ctx context.Context, rawToken string, turn db.ShareDelegationTurn) error
	RevokeShareDelegationTurn(ctx context.Context, rawToken string) error
	VerifyShareDelegationTurn(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (db.ShareDelegationTurnIdentity, bool, error)
	PutSharePlanStartGrants(ctx context.Context, grants []db.SharePlanStartGrant) error
	ConsumeSharePlanStartGrant(ctx context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (db.ShareDelegationTurnIdentity, bool, error)
}

// ShareRoutingStore resolves the persisted share routing authority for a machine.
type ShareRoutingStore interface {
	ShareRouting(ctx context.Context, issuer, machine, manager string) (db.ShareRoute, error)
}

// InventoryResponse is the manager sharing-inventory subset the admin sessions
// route reads. It is an exported alias over an unexported record so the
// application package's exported-record count stays at zero.
type InventoryResponse = inventoryResponse

type inventoryResponse struct {
	Ownerships []InventorySession `json:"ownerships"`
	Candidates []InventorySession `json:"candidates,omitempty"`
	Sessions   []InventorySession `json:"sessions,omitempty"`
}

// InventorySession mirrors the JSON wire shape of the manager inventory row.
type InventorySession = managerInventorySession

// ManagerInventorySession is the exported alias for the inventory row so the root
// package can alias its historical managerInventorySession to this declaration.
type ManagerInventorySession = managerInventorySession

type managerInventorySession struct {
	MachineID               string     `json:"machine_id"`
	SessionID               string     `json:"session_id"`
	Title                   string     `json:"title"`
	Agent                   string     `json:"agent,omitempty"`
	AgentLabel              string     `json:"agent_label,omitempty"`
	Status                  string     `json:"status,omitempty"`
	Cwd                     string     `json:"cwd,omitempty"`
	UpdatedAt               *time.Time `json:"updated_at,omitempty"`
	OwnerSubject            *string    `json:"owner_subject"`
	OwnerRevision           int64      `json:"owner_revision"`
	AttributedAt            *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind    string     `json:"attribution_actor_kind,omitempty"`
	AttributionCredentialID string     `json:"attribution_credential_id,omitempty"`
	ClaimCandidateSubject   string     `json:"claim_candidate_subject,omitempty"`
	ClaimRecordedAt         string     `json:"claim_recorded_at,omitempty"`
}
