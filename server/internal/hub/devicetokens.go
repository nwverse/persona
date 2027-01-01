package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	handleBus(bus.MethodCredentialRevoked, func(h *Hub, ctx context.Context, c *busConn, raw json.RawMessage) (any, error) {
		return h.devtok.devices.CredentialRevokedRPC(ctx, c.ident.Role == bus.RoleManager, raw, h.store)
	})
}

// One credential per device (docs/protocol/protocol.md "Authentication"). The pairing token in hub.json still opens everything (the CLI,
// apps from before this); an app trades it for a token of its own right after pairing and stops keeping it, so a lost
// phone is revoked alone instead of re-pairing every device. A watch gets an answer-only token: it can do what the
// watch app does (answerReads, answerWrites) and nothing else.

const (
	roleFull     = httpauth.RoleFull
	roleScoped   = httpauth.RoleScoped
	roleAnswer   = httpauth.RoleAnswer
	roleReadOnly = httpauth.RoleReadOnly
	// tokenKindReadOnly is the persisted device_tokens.kind for temporary read-only verification credentials.
	tokenKindReadOnly = httpauth.TokenKindReadOnly
	// roleLink is a persona-link credential (link.go): it opens its machine's link and nothing else.
	roleLink = httpauth.RoleLink
	// roleLinkPair is a pairing code made for one machine's persona-link (`personad hub pair --machine`): all it can
	// do is become that credential.
	roleLinkPair = httpauth.RoleLinkPair

	// codeTokenStoreUnavailable is the stable 503 code for an unanswered token-store lookup.
	codeTokenStoreUnavailable = httpauth.CodeTokenStoreUnavailable
)

// principal is who a request comes from. Only the master token has an empty ID.
type principal struct {
	signed      *signedClient // only for a verified single-resource URL
	ID          string
	Name        string
	Role        string
	Kind        string // persisted enrollment kind; diagnostic fallback
	PairHash    string
	PairExpires time.Time
	ExpiresAt   time.Time // non-zero for expiring device credentials (e.g. roleReadOnly)
	Machine     string    // roleLink, roleLinkPair: the machine in hub.json it is bound to; rolePeer: the peer's hub_id
	// roleExtension: the extension the token was made for and the scopes it opens (extension_scopes.go), and the
	// manager whose extension it is (the one that knew the token): a request that names no manager is its.
	Extension string
	Scopes    []string
	Manager   string
	// extHash, an extension token's hash: what it relays is kept under it, with Manager (relayID), which that manager
	// names when it drops the token (extwire.HubTokenRevoked). extAt: when the hub asked the managers whose it is.
	extHash string
	extAt   time.Time
	// extAuthConn binds the verdict (or its legacy snapshot) to the connection that validated the route and token.
	extAuthConn        *busConn
	extOwner           extwire.OwnerVerdict
	notifyInstallation string
	ptc                *httpauth.PTCVerdict // a ptc_ credential: its owning manager's verdict (assistant_link.go)

	// A persisted device credential supplied this identity. Pairing codes and extensions have IDs too.
	registeredDevice bool
	// pairRedeemed: a pairing code already traded for a device token, still in its grace (pairExpires). Read from the
	// store on every request (pairing codes are never cached), so trading it again fails without a transaction.
	pairRedeemed bool
}

type principalKey struct{}

func principalOf(ctx context.Context) principal {
	if p, ok := ctx.Value(principalKey{}).(principal); ok {
		return p
	}
	return principal{Role: roleFull} // handlers called directly (tests)
}

// devTokens holds the per-hub link-prefix cache and the credential cache/revocation owner.
type devTokens struct {
	devices  httpauth.Credentials
	mu       sync.Mutex // linkCache/linkCached only (ingress.go/onLinkIPv6)
	failures authLimiter
	vpnLocal func(netip.Addr) bool // nil uses the OS interface list
	// onLink lists the IPv6 prefixes on this machine's interfaces (ingress.go); nil reads the OS interface list.
	onLink     func() []netip.Prefix
	linkCache  []netip.Prefix
	linkCached time.Time

	// extFailures are extensions' tokens' failures from the internet, apart: they gate only extensions' tokens
	// (http.go auth).
	extFailures authLimiter
	// Proxy totals are separate too: unverified extensions must not consume devices' budget.
	proxyFailures, proxyExtFailures authLimiter
	// A member's ingress (peer_http.go refuseBlockedSource): the credentials its center accepted lately, and the few
	// others a blocked source may still have the center check.
	vouched       vouchedTokens
	blockedChecks authLimiter
	probes        httpauth.ProbeSessions
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func principalFromIdentity(p httpauth.Principal) principal {
	return principal{
		ID: p.ID, Name: p.Name, Role: p.Role, Kind: p.Kind, PairHash: p.PairHash,
		PairExpires: p.PairExpires, ExpiresAt: p.ExpiresAt, Machine: p.Machine, Scopes: p.Scopes,
		registeredDevice: p.RegisteredDevice, pairRedeemed: p.PairRedeemed,
	}
}

// credentialLookupDeps binds the package-owned authentication flow to the Hub's other credential authorities.
func (h *Hub) credentialLookupDeps() httpauth.LookupDeps[principal] {
	masterToken, cacheLimit := "", 0
	if h.cfg != nil {
		masterToken, cacheLimit = h.cfg.Token, h.cfg.Security.cacheEntries()
	}
	return httpauth.LookupDeps[principal]{
		Store: h.store, MasterToken: masterToken, CacheLimit: cacheLimit, Now: time.Now,
		HashToken:    hashToken,
		FromIdentity: principalFromIdentity,
		AuthorizeExtension: func(ctx context.Context, tok string) (principal, bool) {
			p, ok, _, _, _ := h.authorizeExtension(ctx, tok, nil)
			return p, ok
		},
		AuthorizeProjectTodo: h.authorizeProjectTodo,
		LookupViewLink:       h.lookupViewLink,
		PeerPairPrincipal: func(ctx context.Context, tok string) (principal, bool) {
			fp, ok := h.peerComponent().PeerPairPrincipal(ctx, tok)
			if !ok {
				return principal{}, false
			}
			return principal{ID: fp.ID, Name: fp.Name, Role: fp.Role, Kind: fp.Kind, PairHash: fp.PairHash, Machine: fp.Machine}, true
		},
	}
}

func (h *Hub) touchDeviceToken(id string) {
	store := h.store
	if store == nil || !h.quiesce.begin() {
		return
	}
	h.devtok.devices.Touch(store, id, h.cfg.Security.cacheEntries(), h.quiesce.end)
}

// tokenRoutes mounts the device-token and URL-sign endpoints through hub/httpauth, which owns registration,
// request parsing/validation, typed wire records and error mapping (H11, #34788). The root keeps the Hub state
// and supplies narrow host adapters; credential decisions and revocation live in httpauth.
func (h *Hub) tokenRoutes(api *http.ServeMux) {
	httpauth.RegisterTokenRoutes(api, h.tokenDeps())
}

// tokenDeps binds the httpauth token routes to this Hub's store, auth, push/phone projections and side effects.
func (h *Hub) tokenDeps() httpauth.TokenDeps {
	return httpauth.TokenDeps{
		Principal: func(r *http.Request) httpauth.Principal {
			return principalOf(r.Context()).facts()
		},
		HashToken:      hashToken,
		RandomHex:      randomHex,
		Store:          func() httpauth.TokenStore { return h.store },
		ValidScopes:    validDeviceScopes,
		ScopedDenied:   httpauth.ScopedPermissionDenied,
		MachineRevoked: func(machine string) bool { return h.isMachineRevoked(wireids.MachineID(machine), "") },
		LinkEntry: func(machine string) (string, bool) {
			mc := h.knownEntry(machine)
			if mc == nil || mc.Kind != kindLink {
				return "", false
			}
			return mc.Name, true
		},
		// The fallback names are product data that must keep its existing Chinese bytes; the hard-coded-text
		// baseline pins this file at two occurrences, so the literals stay in the root adapter.
		DefaultName: func(kind, machine string) string {
			name := map[string]string{"phone": "iPhone", "watch": "Apple Watch"}[kind]
			if kind == "link" {
				if mc := h.knownEntry(machine); mc != nil {
					name = mc.Name + " 的 Persona Link"
				}
			}
			if name == "" {
				name = "设备"
			}
			return name
		},
		AuthFailure:   h.failureBudget().Failure,
		SecurityError: h.securityError,
		ReplaceToken: func(ctx context.Context, newID, kind, old string) string {
			return h.devtok.devices.ReplaceDeviceToken(ctx, h.revocationDeps(), newID, kind, old)
		},
		RevokeOtherLink: func(ctx context.Context, machine, keepID string) {
			h.devtok.devices.RevokeOtherLinkTokens(ctx, h.revocationDeps(), machine, keepID)
		},
		MachineAudit:     h.machineTrust().Audit,
		NameAfterSystem:  h.naming().NameAfterSystem,
		MachinePending:   h.trust.Pending,
		NotifyJoining:    h.notifyComputerJoining,
		NotifyPairing:    h.notifyPairing,
		RecoverySelfList: func(r *http.Request) bool { return compat.RecoverySelfList(r.Context()) },
		PushRoutes:       func() map[string]push.Route { return h.push.RoutesByCredential() },
		PhonePrimary:     h.phonePrimaryView,
		Online:           h.onlineCredentials,
		Revoked: func(id string) {
			h.devtok.devices.RevokeCredential(id, h.revocationDeps())
		},
		SendRevocations: func() { h.peerComponent().SendRevocations(federation.NewlyReachable(nil, h.topologyView())) },
		SignedURL:       func(r *http.Request) bool { return signedURLOf(r.Context()) },
		SignURL: func(ctx context.Context, raw string, now time.Time) (string, time.Time, error) {
			return h.signURLForPrincipal(principalOf(ctx), requestClientOf(ctx), raw, now)
		},
		ForbiddenSignErr: errURLSignForbidden,
		Logf:             h.logf,
	}
}

// onlineCredentials returns the sorted distinct credential IDs with an active client WebSocket or Persona Link.
func (h *Hub) onlineCredentials() []string {
	seen := map[string]struct{}{}
	h.mu.Lock()
	for c := range h.clients {
		if c.device != "" {
			seen[c.device] = struct{}{}
		}
	}
	h.mu.Unlock()
	h.relay.mu.Lock()
	for l := range h.relay.links {
		if l.tokenID != "" {
			seen[l.tokenID] = struct{}{}
		}
	}
	h.relay.mu.Unlock()
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// revocationDeps adapts the credential-owned revocation sequence to Hub state. Detach runs under h.mu and only
// removes registrations; the returned closure closes collected client connections after h.mu is released.
func (h *Hub) revocationDeps() httpauth.RevocationDeps {
	return httpauth.RevocationDeps{
		Store:                    h.store,
		Logf:                     h.logf,
		LinkSwitchUnderWay:       h.linkSwitchUnderWay,
		SendRevocations:          func() { h.peerComponent().SendRevocations(federation.NewlyReachable(nil, h.topologyView())) },
		InvalidateSignedDevice:   h.invalidateSignedDevice,
		RevokeFederationIdentity: func(id string) { h.peerComponent().RevokeIdentity(id) },
		PreviewDeviceRevoked:     h.previewDeviceRevoked,
		NotifyManagers: func(id string) {
			go func() {
				_ = h.notifyManagers(bus.EventCredentialRevoked, bus.DeviceCredential{ID: id})
			}()
		},
		Detach: func(id string) (func(), int) {
			h.mu.Lock()
			for deviceID, r := range h.phoneTools {
				if deviceID == id || r.CredentialID == id {
					delete(h.phoneTools, deviceID)
					delete(h.wokeAt, deviceID)
				}
			}
			delete(h.clientOS, id)
			delete(h.rings.devices, id) // its kept notify events (notifyring.go)
			var gone []*client
			for c := range h.clients {
				if c.device == id {
					c.phone = false
					gone = append(gone, c)
				}
			}
			h.mu.Unlock()
			return func() {
				for _, c := range gone {
					h.stopClientTerminalOutputs(c)
					c.conn.CloseNow()
				}
			}, len(gone)
		},
		AfterDetach: func() {
			h.phoneToolsChanged()
			h.devicesChanged()
			h.wakePhoneWrites()
		},
		CloseLinks: func(id string) int {
			links := h.closeLinks(id) + h.peerComponent().ClosePeerLinksOf(id)
			// Its extension calls, port forwards, live screens and previews (extension_calls.go).
			return links + h.dropRelayed(id)
		},
		PeerUnpair: func(id string) {
			if hub := h.peerComponent().PeerForCredential(id); hub != "" { // a peer's credential: that pairing ends
				go func() {
					if _, err := h.peerComponent().UnpairPeer(context.Background(), hub, true); err != nil {
						h.logf("mesh: unpair after revoking %s: %v", id, err)
					}
				}()
			}
		},
		RevokePush: h.revokePushCredential,
	}
}

func requestRole(r *http.Request) string { return principalOf(r.Context()).Role }

// facts projects the existing request principal without sharing connection handles.
func (p principal) facts() httpauth.Principal {
	return httpauth.Principal{
		ID: p.ID, Name: p.Name, Kind: p.Kind, Role: p.Role, Machine: p.Machine,
		PairHash: p.PairHash, PairRedeemed: p.pairRedeemed, PairExpires: p.PairExpires,
		Scopes: p.Scopes, ExpiresAt: p.ExpiresAt, RegisteredDevice: p.registeredDevice,
		Extension: p.Extension, Manager: p.Manager, ProjectTodo: p.ptc != nil,
	}
}
