package usagequota

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
)

// AgyIdentity is the signed-in Antigravity account facts attached to a usage
// sample. The account key is derived from the cleaned email so a wrapper, the
// built-in companion and a profile row merge as one account. The alias keeps
// the field shape available to the node's white-box tests without counting an
// exported-field record.
type AgyIdentity = agyIdentity

type agyIdentity struct {
	Name       string
	Plan       string
	AccountKey string
}

type agyIdentityEntry struct {
	value AgyIdentity
	ok    bool
	at    time.Time
}

// AgyWrapperMemory is what the agy wrapper probes remember between rounds,
// keyed by launcher name and path. It lives as long as the node and holds one
// entry per discovered wrapper. The TTLs are supplied by the caller so the
// node keeps its interval/backoff policy; the directory memory tracks a
// wrapper's ~/.gemini alongside its identity.
type AgyWrapperMemory struct {
	mu                  sync.Mutex
	ids                 map[string]agyIdentityEntry
	cliUnsupportedUntil map[string]time.Time
	dirs                usagedir.Memory
}

// NewAgyWrapperMemory builds an empty memory.
func NewAgyWrapperMemory() *AgyWrapperMemory { return &AgyWrapperMemory{} }

// Identity returns the cached account and whether it is still fresh for the
// supplied TTL. A failed read is fresh for failedTTL, with no account, so the
// subcommand reports the quota anonymously meanwhile.
func (m *AgyWrapperMemory) Identity(key string, now time.Time, freshTTL, failedTTL time.Duration) (AgyIdentity, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, seen := m.ids[key]
	if !seen {
		return AgyIdentity{}, false
	}
	ttl := freshTTL
	if !e.ok {
		ttl = failedTTL
	}
	return e.value, Fresh(e.at, now, ttl)
}

// StoreIdentity records an account read. A failed read (ok=false) stores the
// zero identity so a later successful round starts clean.
func (m *AgyWrapperMemory) StoreIdentity(key string, id AgyIdentity, ok bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil {
		m.ids = map[string]agyIdentityEntry{}
	}
	if !ok {
		id = AgyIdentity{}
	}
	m.ids[key] = agyIdentityEntry{value: id, ok: ok, at: now}
}

// InvalidateIdentity drops the cached identity and forgets the learned gemini
// directory for the key.
func (m *AgyWrapperMemory) InvalidateIdentity(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ids, key)
	m.dirs.Learn(key, "")
}

// CLISupported reports whether the wrapper's `usage` subcommand is still
// believed available at now.
func (m *AgyWrapperMemory) CLISupported(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !now.Before(m.cliUnsupportedUntil[key])
}

// MarkCLIUnsupported remembers that the wrapper lacks `usage` until now+retry.
func (m *AgyWrapperMemory) MarkCLIUnsupported(key string, now time.Time, retry time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cliUnsupportedUntil == nil {
		m.cliUnsupportedUntil = map[string]time.Time{}
	}
	m.cliUnsupportedUntil[key] = now.Add(retry)
}

// Reset clears identities, CLI capability and directory memory (test fixture
// isolation and a full collector reset).
func (m *AgyWrapperMemory) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids, m.cliUnsupportedUntil = nil, nil
	m.dirs.Reset()
}

// Gemini returns the learned ~/.gemini directory for key.
func (m *AgyWrapperMemory) Gemini(key string) string { return m.dirs.Gemini(key) }

// UsageOnly reports whether the wrapper's usage-only directory is still fresh.
func (m *AgyWrapperMemory) UsageOnly(key string, now time.Time) bool {
	return m.dirs.UsageOnly(key, now)
}

// SourceOnly marks that the source directory must be read until until.
func (m *AgyWrapperMemory) SourceOnly(key string, until time.Time) {
	m.dirs.SourceOnly(key, until)
}

// Learn records the gemini directory for key.
func (m *AgyWrapperMemory) Learn(key, gemini string) { m.dirs.Learn(key, gemini) }
