package models

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// QuotaConcurrency populates the read-only advisory view on admission GET/PUT responses.
// Resolve sources before taking the admission lock in inFlight, and read the documents once for the whole view.
func (c *Component) QuotaConcurrency(ctx context.Context, view assistantwire.AdmissionView, now time.Time, inFlight func(LauncherGroup) int) []assistantwire.QuotaConcurrency {
	cfg := view.Settings
	if len(cfg.LauncherGroups) == 0 || (cfg.Enabled != nil && !*cfg.Enabled) {
		return nil
	}
	snaps := c.quotaSnapshots(now)
	var out []assistantwire.QuotaConcurrency
	for _, group := range cfg.LauncherGroups {
		limit, ok := c.groupConcurrency(ctx, group, view.Machines, snaps)
		if !ok {
			continue
		}
		used := 0
		if inFlight != nil {
			used = inFlight(group)
		}
		suggested := min(group.Cap, limit)
		out = append(out, assistantwire.QuotaConcurrency{
			Group: group.Name, Cap: group.Cap, MaxConcurrency: limit,
			SuggestedCap: suggested, InFlight: used, OverLimit: used > suggested,
		})
	}
	return out
}

// A group counts every model and every computer. Unlike routing a single
// candidate, we cannot take the first match. Any overlapping pool must cover
// the entire group, and even identical pool IDs in two documents are distinct.
func (c *Component) groupConcurrency(ctx context.Context, g LauncherGroup, machines []assistantwire.AdmissionMachineView, snaps []quotaSnapshot) (int, bool) {
	if g.Cap <= 0 || len(g.Launchers) == 0 || (g.QuotaPool != nil && !g.QuotaPool.Valid()) {
		return 0, false
	}
	var limit int
	for _, snap := range snaps {
		for _, pool := range snap.snap.Pools() {
			names := pool.Launchers()
			if !slices.ContainsFunc(g.Launchers, func(l string) bool { return slices.Contains(names, strings.TrimSpace(l)) }) {
				continue
			}
			n, ok := pool.MaxConcurrency()
			if limit != 0 || !ok || snap.stale || snap.failing || !pool.Healthy() || snap.source == "" {
				return 0, false
			}
			for _, name := range g.Launchers {
				launcher := strings.TrimSpace(name)
				if !pool.Serves(launcher, "") || !c.groupSourceMatches(ctx, g, machines, launcher, snap, pool.Provider()) {
					return 0, false
				}
			}
			limit = n
		}
	}
	return limit, limit > 0
}

// As in quotaPoolFor, the source must read this launcher or be its gateway.
// A direct name cannot override a conflicting gateway binding on any computer.
func (c *Component) groupSourceMatches(ctx context.Context, g LauncherGroup, machines []assistantwire.AdmissionMachineView, launcher string, snap quotaSnapshot, provider string) bool {
	matches := func(p GatewayQuotaPool) bool {
		return p.Source == snap.source && (p.Provider == "auto" || p.Provider == provider)
	}
	if g.QuotaPool != nil {
		return matches(*g.QuotaPool)
	}
	// Without a known machine list, an unbound group cannot verify that no computer routes this launcher through a conflicting gateway.
	if len(machines) == 0 {
		return false
	}
	for _, m := range machines {
		bound, ok, conflict := c.resolveGatewayPoolFor(ctx, string(m.ID), launcher)
		if conflict {
			return false
		}
		if ok {
			if !matches(bound) {
				return false
			}
		} else if snap.launcher != launcher {
			return false
		}
	}
	return true
}
