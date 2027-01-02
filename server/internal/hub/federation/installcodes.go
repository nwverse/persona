package federation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// InstallCodeTTL is how long an install code is good for; it works once.
const InstallCodeTTL = 10 * time.Minute

// InstallCodePrefix starts every install code, so it is never mistaken for a token of another kind.
const InstallCodePrefix = "mi_"

var installCodeShape = lazyre.New(`^mi_[0-9a-f]{32}$`)

// ValidInstallCode reports whether code has the one-time manager install-code shape.
func ValidInstallCode(code string) bool { return installCodeShape.MatchString(code) }

// ErrInstallCode is the unknown, expired or already-used refusal.
var ErrInstallCode = errors.New("this install code is unknown, expired or used already")

var (
	errBuiltinNotService = errors.New("the built-in manager is not a service of its own on this hub: set assistant.mode " +
		"to service (persona-hub manager-mode service) and switch the hub over (persona-hub switch) first")
	errBuiltinRemote  = errors.New("the built-in manager's code is traded only from this hub's machine or its local network")
	errBuiltinKind    = errors.New("this is the built-in manager's code: trade it with persona-manager join --builtin")
	errNotBuiltinKind = errors.New("this is not the built-in manager's code (persona-hub manager-code prints one)")
)

// InstallCodeStore is the manager roster's install-code transaction surface. RedeemManagerInstallCode consumes the
// code and saves the replacement token hash in one database transaction.
type InstallCodeStore interface {
	AddManagerInstallCode(ctx context.Context, hash string, c db.ManagerInstallCode) error
	RedeemManagerInstallCode(ctx context.Context, codeHash, tokenHash string) (*db.ManagerInstallCode, string, error)
	ExpireManagerInstallCode(ctx context.Context, hash string) (bool, error)
	ManagerInstallCodeByHash(ctx context.Context, hash string) (*db.ManagerInstallCode, error)
}

// InstallCodeDeps connects the code rules to the Hub's existing credentials, source classification and roster effects.
// Store is called for each operation so tests and a store that becomes available after startup see the current one.
type InstallCodeDeps = installCodeDeps

type installCodeDeps struct {
	Store           func() InstallCodeStore
	ValidManagerID  func(string) bool
	NewManagerToken func() string

	BuiltinServiceBound func() bool
	PublicSource        func(*http.Request) bool
	DRQuarantined       func() bool
	RateFail            func(key string, now time.Time)
	Logf                func(format string, args ...any)
	Changed             func()
	HangUp              func(id string)
}

// InstallCodes owns install-code generation, redemption, admission and plaintext voiding. The log throttle is part
// of this instance, not recreated for each HTTP request.
type InstallCodes struct {
	deps InstallCodeDeps

	voidMu   sync.Mutex
	nextVoid time.Time
}

// Configure replaces the Hub-provided ports without resetting the log throttle.
func (c *InstallCodes) Configure(deps InstallCodeDeps) { c.deps = deps }

func (c *InstallCodes) store() InstallCodeStore {
	if c == nil || c.deps.Store == nil {
		return nil
	}
	return c.deps.Store()
}

// New makes a one-time code for manager id (a new one, or one moving to another place) and keeps its hash.
func (c *InstallCodes) New(ctx context.Context, id, name string) (string, time.Time, error) {
	s := c.store()
	if s == nil {
		return "", time.Time{}, errors.New("no database")
	}
	if c.deps.ValidManagerID == nil || !c.deps.ValidManagerID(id) {
		return "", time.Time{}, fmt.Errorf("bad manager id %q", id)
	}
	code := InstallCodePrefix + randomHex(16)
	until := time.Now().Add(InstallCodeTTL).UTC().Truncate(time.Second)
	if err := s.AddManagerInstallCode(ctx, hashToken(code), db.ManagerInstallCode{ManagerID: id, Name: name, ExpiresAt: until}); err != nil {
		return "", time.Time{}, err
	}
	return code, until, nil
}

// Mint makes a built-in manager code through an already opened store, for `hub setup`, which has no running Hub.
func Mint(ctx context.Context, store InstallCodeStore, id, name string) (string, time.Time, error) {
	c := &InstallCodes{deps: InstallCodeDeps{
		Store:          func() InstallCodeStore { return store },
		ValidManagerID: func(v string) bool { return v == id },
	}}
	return c.New(ctx, id, name)
}

// Redeem trades an install code for its manager's bus token, once. A manager that had a token gets a new one (moved,
// or installed again): the old one stops working and a connection that came with it is hung up. The code is used and
// the token saved in one transaction, so a save that fails (or a client that went away) leaves the code good for a
// retry. The old connections and roster effects happen only after that transaction succeeds.
func (c *InstallCodes) Redeem(ctx context.Context, code string) (id, name, token string, err error) {
	s := c.store()
	if s == nil {
		return "", "", "", errors.New("no database")
	}
	if !ValidInstallCode(code) {
		return "", "", "", ErrInstallCode
	}
	tok := c.deps.NewManagerToken()
	used, name, err := s.RedeemManagerInstallCode(ctx, hashToken(code), hashToken(tok))
	if err != nil {
		return "", "", "", err
	}
	if used == nil {
		return "", "", "", ErrInstallCode
	}
	if c.deps.HangUp != nil {
		c.deps.HangUp(used.ManagerID)
	}
	if c.deps.Logf != nil {
		c.deps.Logf("managers: [%s] traded its install code", used.ManagerID)
	}
	if c.deps.Changed != nil {
		c.deps.Changed()
	}
	return used.ManagerID, name, tok, nil
}

// BuiltinJoinRefused says why code may not be traded by r's join now, without spending it (status 0: no reason here,
// the redemption judges). A code is traded only by the join of its kind (builtin: persona-manager join --builtin,
// 409 either way); the built-in manager's only while it is a service of its own here (409), and only from this hub's
// machine or its local network (403). A code the store cannot look up is refused (503): the checks must not be skipped.
func (c *InstallCodes) BuiltinJoinRefused(r *http.Request, code string, builtin bool) (status int, errCode string, err error) {
	s := c.store()
	if s == nil || !ValidInstallCode(code) {
		return 0, "", nil
	}
	record, err := s.ManagerInstallCodeByHash(r.Context(), hashToken(code))
	if err != nil {
		return http.StatusServiceUnavailable, "", err
	}
	isBuiltin := record != nil && record.ManagerID == assistantwire.AssistantID
	switch {
	case record == nil: // unknown, expired or used: redemption says so (and counts it)
		return 0, "", nil
	case isBuiltin && !builtin:
		return http.StatusConflict, "builtin_code", errBuiltinKind
	case !isBuiltin && builtin:
		return http.StatusConflict, "not_builtin_code", errNotBuiltinKind
	case isBuiltin && c.deps.BuiltinServiceBound != nil && !c.deps.BuiltinServiceBound():
		return http.StatusConflict, "builtin_not_service", errBuiltinNotService
	case isBuiltin && c.deps.PublicSource != nil && c.deps.PublicSource(r):
		return http.StatusForbidden, "builtin_local_only", errBuiltinRemote
	}
	return 0, "", nil
}

// ExpireCode voids an untraded code without rate counting or roster effects, for Setup's cleanup after its install
// process exits. It reports whether a still-valid code was expired.
func ExpireCode(ctx context.Context, store InstallCodeStore, code string) (bool, error) {
	if code == "" {
		return false, nil
	}
	return store.ExpireManagerInstallCode(ctx, hashToken(code))
}

// VoidPlaintext voids an install code that came over plaintext from the internet (refused): it crossed the internet
// in the clear, so whoever saw it on the way must not trade it over TLS. The manager shows as its code expired, and
// the app offers a new one. A code that voided nothing (not one, unknown or used already) counts against the source
// key, as an unknown code over TLS does, so no source makes the store look codes up unbounded. The store not
// answering counts nothing (as on the bus: an outage must not lock an address out), and is logged at most once a minute.
func (c *InstallCodes) VoidPlaintext(ctx context.Context, key, code string) {
	if c.deps.DRQuarantined != nil && c.deps.DRQuarantined() {
		return
	}
	s := c.store()
	if s == nil || code == "" {
		return
	}
	fail := func() {
		if c.deps.RateFail != nil {
			c.deps.RateFail(key, time.Now())
		}
	}
	if !ValidInstallCode(code) {
		fail()
		return
	}
	ok, err := s.ExpireManagerInstallCode(ctx, hashToken(code))
	switch {
	case err != nil:
		now := time.Now()
		c.voidMu.Lock()
		allow := !now.Before(c.nextVoid)
		if allow {
			c.nextVoid = now.Add(time.Minute)
		}
		c.voidMu.Unlock()
		if allow && c.deps.Logf != nil {
			c.deps.Logf("managers: could not void an install code sent over plaintext from the internet: %v", err)
		}
	case ok:
		if c.deps.Logf != nil {
			c.deps.Logf("managers: voided an install code sent over plaintext from the internet")
		}
		if c.deps.Changed != nil {
			c.deps.Changed()
		}
	default:
		fail()
	}
}
