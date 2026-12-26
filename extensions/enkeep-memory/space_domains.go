package main

import (
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// observeSpaceDomain records a Hub-resolved (space, domain) pair observed on a
// live memory.entries, memory.recall, or memory.tension_brief request. When a
// space's domain is newly observed or changed, derived recall privacy cache is
// cleared and any already-warm recall hot index is refreshed asynchronously in
// the background so live requests immediately apply the updated domain without
// blocking or returning not_ready.
func (a *app) observeSpaceDomain(space, domain string) bool {
	if a == nil {
		return false
	}
	sp := strings.ToLower(strings.TrimSpace(space))
	dom := memsrc.NormalizeSpaceDomain(domain)
	if sp == "" || dom == "" {
		return false
	}
	a.spaceDomainsMu.Lock()
	if a.spaceDomains != nil && a.spaceDomains[sp] == dom {
		a.spaceDomainsMu.Unlock()
		return false
	}
	if a.spaceDomains == nil {
		a.spaceDomains = make(map[string]string, 4)
	}
	a.spaceDomains[sp] = dom
	a.spaceDomainsMu.Unlock()
	a.recallDerived.Store(nil)
	if a.recallIndex.Load() != nil {
		a.scheduleRecallIndexBuild()
	}
	return true
}

// mergeSpaceDomainsFromSidecar seeds or refreshes spaceDomains from
// Hub-resolved space_domain fields stored in wirePlacesSidecar without
// overwriting a more recent live observation when the sidecar has none.
func (a *app) mergeSpaceDomainsFromSidecar(sc *wirePlacesSidecar) bool {
	if a == nil || sc == nil {
		return false
	}
	updates := map[string]string{}
	for _, c := range sc.Conversations {
		sp := strings.ToLower(strings.TrimSpace(c.Space))
		dom := memsrc.NormalizeSpaceDomain(c.SpaceDomain)
		if sp != "" && dom != "" {
			updates[sp] = dom
		}
	}
	for _, s := range sc.Sessions {
		if !s.Found || s.Main || s.Project != "" {
			continue
		}
		sp := strings.ToLower(strings.TrimSpace(s.Space))
		dom := memsrc.NormalizeSpaceDomain(s.SpaceDomain)
		if sp != "" && dom != "" {
			updates[sp] = dom
		}
	}
	if len(updates) == 0 {
		return false
	}
	changed := false
	a.spaceDomainsMu.Lock()
	if a.spaceDomains == nil {
		a.spaceDomains = make(map[string]string, len(updates))
	}
	for sp, dom := range updates {
		if a.spaceDomains[sp] != dom {
			a.spaceDomains[sp] = dom
			changed = true
		}
	}
	a.spaceDomainsMu.Unlock()
	if changed {
		a.recallDerived.Store(nil)
		if a.recallIndex.Load() != nil {
			a.scheduleRecallIndexBuild()
		}
	}
	return changed
}

// spaceDomainsSnapshot returns a defensive copy of the learned Hub space->domain
// registry, or nil when no Hub space domains have been observed yet (preserving
// interface-layer fallback for older hubs).
func (a *app) spaceDomainsSnapshot() map[string]string {
	if a == nil {
		return nil
	}
	a.spaceDomainsMu.RLock()
	if len(a.spaceDomains) == 0 {
		a.spaceDomainsMu.RUnlock()
		return nil
	}
	out := make(map[string]string, len(a.spaceDomains))
	for k, v := range a.spaceDomains {
		out[k] = v
	}
	a.spaceDomainsMu.RUnlock()
	return out
}
