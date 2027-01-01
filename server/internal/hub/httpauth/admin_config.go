package httpauth

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// AdminConfig is hub.json's "admin": who may open the admin UI and how long a sign-in lasts
// (docs/operations/admin.md). The exported name aliases the unexported record so the
// application-layer package adds no app-exported-record while keeping every JSON tag and the
// hub configuration layout.
type AdminConfig = adminConfig

type adminConfig struct {
	Access       string   `json:"access,omitempty"`
	CIDRs        []string `json:"cidrs,omitempty"`
	SessionHours int      `json:"session_hours,omitempty"`
	// FirstSetup "code" requires the one-time setup code from every source, not only loopback.
	FirstSetup string `json:"first_setup,omitempty"`
}

const FirstSetupCode = "code"

const (
	AccessLoopback = "loopback"
	AccessLAN      = "lan"
	AccessCIDRs    = "cidrs"
	AccessAny      = "any"
)

func (c AdminConfig) SessionLifetime() int { return positiveOr(c.SessionHours, 12) }

func ValidAccess(s string) bool {
	switch s {
	case "", AccessLoopback, AccessLAN, AccessCIDRs, AccessAny:
		return true
	}
	return false
}

// ParseCIDRs accepts networks and single addresses (a bare address is a /32 or /128).
func ParseCIDRs(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, netip.PrefixFrom(p.Addr().Unmap(), min(p.Bits(), p.Addr().Unmap().BitLen())).Masked())
			continue
		}
		if a, err := netip.ParseAddr(s); err == nil {
			a = a.Unmap().WithZone("")
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		} else {
			return nil, fmt.Errorf("not a network: %q", s)
		}
	}
	return out, nil
}

func SplitList(s string) []string {
	var out []string
	for _, item := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// AdminEnv is the deployment-given scope (PERSONA_ADMIN_ACCESS/_CIDRS); nil when unset.
func AdminEnv() *AdminConfig {
	access := strings.TrimSpace(identity.Getenv("PERSONA_ADMIN_ACCESS"))
	if access == "" {
		return nil
	}
	return &AdminConfig{Access: access, CIDRs: SplitList(identity.Getenv("PERSONA_ADMIN_CIDRS"))}
}

// JSONObject is hub.json as an edit sees it.
type JSONObject = managerconf.Object

var (
	ParseJSONObject = managerconf.ParseObject
)

// HubJSONMu serializes this process's hub.json edits; the directory lock handles other processes.
var HubJSONMu sync.Mutex

func EditHubJSON(dir string, edit func(o *JSONObject) error) error {
	HubJSONMu.Lock()
	defer HubJSONMu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := managerconf.LockDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(dir, "hub.json")
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	o, err := ParseJSONObject(b)
	if err != nil {
		return fmt.Errorf("%s: %w (not changed)", path, err)
	}
	if err := edit(o); err != nil {
		return err
	}
	out, err := o.Indented()
	if err != nil {
		return err
	}
	return managerconf.WriteFileAtomic(path, out, 0o600)
}

func ReadHubJSON(dir string) (*JSONObject, error) {
	b, err := os.ReadFile(filepath.Join(dir, "hub.json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return ParseJSONObject(b)
}

func positiveOr(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

func (a *Admin) fileConfig() AdminConfig {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	return a.file
}

// ReplaceFile updates the live file value, leaving the deployment override in place.
func (a *Admin) ReplaceFile(file AdminConfig) {
	a.settingsMu.Lock()
	a.file = file
	a.settingsMu.Unlock()
}

func (a *Admin) applyFileAccess(access string, cidrs []string) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	a.file.Access = access
	if access == AccessCIDRs {
		a.file.CIDRs = cidrs
	}
}

// Scope never falls back to the file when an environment override is invalid.
func (a *Admin) Scope() AdminScope {
	a.settingsMu.Lock()
	cfg, fromEnv := a.file, a.env != nil
	if fromEnv {
		cfg = *a.env
	}
	a.settingsMu.Unlock()
	scope, err := ScopeFrom(cfg)
	if err != nil {
		a.settingsMu.Lock()
		changed := a.bad != err.Error()
		a.bad = err.Error()
		a.settingsMu.Unlock()
		if changed {
			a.logf("admin: %v; the admin UI is limited to this machine until it is fixed", err)
		}
		return AdminScope{Access: AccessLoopback, FromEnv: fromEnv}
	}
	scope.FromEnv = fromEnv
	if a.d.Security != nil {
		scope.Trusted, _ = ParseCIDRs(a.security().TrustedCIDRs)
	}
	return scope
}

func (a *Admin) ConfiguredName() string {
	a.settingsMu.Lock()
	name := a.name
	a.settingsMu.Unlock()
	if name != nil {
		return *name
	}
	if a.d.InitialName == nil {
		return ""
	}
	return strings.TrimSpace(a.d.InitialName())
}

func (a *Admin) applyHubName(name string) {
	a.settingsMu.Lock()
	a.name = &name
	a.settingsMu.Unlock()
}

// Reload reads hub.json's "admin" and "name" again: what `personad hub admin access` changed on this machine.
func (a *Admin) Reload() error {
	o, err := ReadHubJSON(a.d.Dir)
	if err != nil {
		return err
	}
	var file AdminConfig
	if raw, ok := o.Get("admin"); ok {
		if err := json.Unmarshal(raw, &file); err != nil {
			return err
		}
	}
	var name string
	if raw, ok := o.Get("name"); ok {
		_ = json.Unmarshal(raw, &name)
	}
	var env *AdminConfig
	if a.d.Env != nil {
		env = a.d.Env()
	}
	a.settingsMu.Lock()
	name = strings.TrimSpace(name)
	a.file, a.name, a.env = file, &name, env
	a.settingsMu.Unlock()
	a.logf("admin: access is now %s", a.Scope().Access)
	return nil
}
