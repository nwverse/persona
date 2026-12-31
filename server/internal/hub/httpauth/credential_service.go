package httpauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Credential roles are the persisted device-token role wire values (docs/protocol/protocol.md "Authentication").
const (
	RoleFull     = "full"
	RoleScoped   = "scoped"
	RoleAnswer   = "answer"
	RoleReadOnly = "readonly"
	// TokenKindReadOnly is the persisted device_tokens.kind for temporary read-only verification credentials.
	TokenKindReadOnly = "readonly"
	// RoleLink is a persona-link credential: it opens its machine's link and nothing else.
	RoleLink = "link"
	// RoleLinkPair is a pairing code made for one machine's persona-link: all it can do is become that credential.
	RoleLinkPair = "link_pair"
	// RolePeer is another hub's mesh link.
	RolePeer = "peer"
	// RolePeerPair is a hub peer pairing code.
	RolePeerPair = "peer_pair"

	ExtTokenPrefix = "pext_"
	ViewLinkPrefix = "jv_"
	PeerPath       = "/api/v1/peer"
	PeerPairPath   = "/api/v1/peer/pair"
)

// CodeTokenStoreUnavailable (503): the token store did not answer, so there is no verdict on the token: not counted,
// and not a 401, which apps read as their credential being revoked.
const CodeTokenStoreUnavailable = "token_store_unavailable"

// LookupStore is the durable credential read surface authentication needs.
type LookupStore = lookupStore

type lookupStore interface {
	DeviceTokenByHash(context.Context, string) (*db.DeviceToken, error)
	PairTokenByHash(context.Context, string) (*db.PairToken, error)
}

// LookupDeps supplies the other credential authorities without making httpauth import the hub root. P is the hub's
// request-principal type, including connection-only extension, project-to-do and signed-URL state.
type LookupDeps[P any] = lookupDeps[P]

type lookupDeps[P any] struct {
	Store       LookupStore
	MasterToken string
	CacheLimit  int
	Now         func() time.Time
	HashToken   func(string) string

	FromIdentity         func(Principal) P
	AuthorizeExtension   func(context.Context, string) (P, bool)
	AuthorizeProjectTodo func(context.Context, string) (P, bool, error)
	LookupViewLink       func(string) (P, bool)
	PeerPairPrincipal    func(context.Context, string) (P, bool)
}

// Credentials owns the device-token cache and the credential decisions built on it.
type Credentials = credentials

type credentials struct {
	DeviceCache
}

// Authenticate maps a bearer token to its principal and treats a store outage as refusal, as health and link callers
// have always done. Request authentication uses Resolve directly so it can distinguish an unavailable store.
func (c *credentials) Authenticate[P any](ctx context.Context, tok string, d LookupDeps[P]) (P, bool) {
	p, ok, _ := c.Resolve(ctx, tok, d)
	return p, ok
}

// Resolve maps a bearer token to its identity. ok is false for an unknown or revoked credential. A non-nil error
// means the store did not answer and says nothing about whether the credential exists; callers must not turn it
// into a revocation or a 401 (#3217).
func (c *credentials) Resolve[P any](ctx context.Context, tok string, d LookupDeps[P]) (P, bool, error) {
	var zero P
	if tok == "" {
		return zero, false, nil
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(d.MasterToken)) == 1 {
		return d.FromIdentity(Principal{Role: RoleFull}), true, nil
	}
	if strings.HasPrefix(tok, ExtTokenPrefix) { // the manager made it and says whose it is (extensions_link.go)
		p, ok := d.AuthorizeExtension(ctx, tok)
		return p, ok, nil
	}
	if IsPTCToken(tok) { // project to-do credential: its owning manager decides
		return d.AuthorizeProjectTodo(ctx, tok)
	}
	if strings.HasPrefix(tok, ViewLinkPrefix) { // short-lived read-only view link (view_links.go)
		p, ok := d.LookupViewLink(tok)
		return p, ok, nil
	}
	if d.Store == nil {
		if strings.HasPrefix(tok, "jd_") || strings.HasPrefix(tok, "jp_") || strings.HasPrefix(tok, "jx_") {
			return zero, false, errors.New("token store unavailable")
		}
		return zero, false, nil
	}
	if strings.HasPrefix(tok, "jx_") { // a code pairing another hub (peer_pair.go)
		if p, ok := d.PeerPairPrincipal(ctx, tok); ok {
			return p, true, nil
		}
		return zero, false, nil
	}
	hash := d.HashToken(tok)
	if strings.HasPrefix(tok, "jp_") {
		pt, err := d.Store.PairTokenByHash(ctx, hash)
		if err != nil {
			return zero, false, err
		}
		if pt == nil {
			return zero, false, nil
		}
		// Revoking the paired device expires this row, ending its redemption grace too.
		until := PairExpires(pt)
		if !time.Now().Before(until) {
			return zero, false, nil
		}
		role := RoleFull
		if pt.MachineID != "" {
			role = RoleLinkPair
		}
		return d.FromIdentity(Principal{
			ID: "pair_" + hash, Role: role, PairHash: hash, PairExpires: until,
			Machine: pt.MachineID, PairRedeemed: pt.UsedAt != nil,
		}), true, nil
	}
	dev, ok, err := c.DeviceCache.Lookup(ctx, d.Store, hash, d.CacheLimit, d.Now)
	if err != nil {
		return zero, false, err
	}
	if !ok {
		return zero, false, nil
	}
	p := Principal{
		ID: dev.ID, Name: dev.Name, Role: dev.Role, Kind: dev.Kind, Machine: dev.MachineID,
		Scopes: dev.Scopes, RegisteredDevice: true,
	}
	if dev.ExpiresAt != nil {
		p.ExpiresAt = *dev.ExpiresAt
	}
	return d.FromIdentity(p), true, nil
}

// CredentialRevokedRPC checks durable credential state for a manager about to deliver a queued message. Only managers
// may ask. The cache's recent revocation fence is consulted first; a missing row is revoked, while a store error is
// returned unchanged.
func (c *credentials) CredentialRevokedRPC(ctx context.Context, manager bool, raw json.RawMessage, store interface {
	DeviceTokens(context.Context) ([]db.DeviceToken, error)
}) (any, error) {
	if !manager {
		return nil, &rpc.Error{Code: "forbidden", Message: "only managers can check device credentials"}
	}
	var p bus.DeviceCredential
	if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" {
		return nil, &rpc.Error{Code: "bad_request", Message: "credential_id is required"}
	}
	revoked, err := c.BusCredentialStatus(ctx, store, p.ID)
	if err != nil {
		return nil, err
	}
	return bus.CredentialStatus{Revoked: revoked}, nil
}

// BusCredentialStatus is the durable verdict behind CredentialRevokedRPC.
func (c *credentials) BusCredentialStatus(ctx context.Context, store interface {
	DeviceTokens(context.Context) ([]db.DeviceToken, error)
}, id string) (bool, error) {
	if c.DeviceCache.Revoked(id) {
		return true, nil
	}
	if store == nil {
		return false, errors.New("no database")
	}
	tokens, err := store.DeviceTokens(ctx)
	if err != nil {
		return false, err
	}
	for _, token := range tokens {
		if token.ID == id {
			expired := token.ExpiresAt != nil && !time.Now().Before(*token.ExpiresAt)
			return token.RevokedAt != nil || expired, nil
		}
	}
	return true, nil
}
