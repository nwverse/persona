package assistant

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A launcher is an address, while the node's scope is the profile or runtime instance
// behind it. Match the instance on the same computer, including other aliases to it.
func (s *Service) candidateLauncherHealth(ctx context.Context, machine, launcher, scope string) (LauncherHealth, bool) {
	var health LauncherHealth
	var bad bool
	if scope == "" {
		health, bad = s.launcherUnusable(ctx, machine, launcher)
	} else {
		health, _ = s.launcherHealth(ctx, machine, launcher)
		bad = health.unusable() && !health.agyQuota() && (health.Kind != errKindUsageLimit || health.QuotaScope == scope)
	}
	if bad && health.Kind != errKindUsageLimit {
		return health, true
	}
	if launcher == "agy" || health.Agent == "agy" {
		return health, false
	}
	now := time.Now()
	limited, _ := s.nodeSessionsWhere(machine, func(sess *proto.Session) bool {
		if !accountQuotaEvidence(sess, now) {
			return false
		}
		if scope != "" {
			return sess.QuotaScope() == scope
		}
		return sess.Launcher == launcher
	})
	if scope != "" {
		if len(limited) != 0 {
			s.recordAccountQuota(ctx, machine, limited, now)
		}
		book := &s.health
		book.mu.Lock()
		s.healthLoadLocked(ctx)
		limit := book.quotaLimits[accountQuotaKey{Machine: machine, Scope: scope}]
		book.mu.Unlock()
		if limit.Reset.After(now) && !quotaCheckedSince(health, limit.Launcher, scope, limit.At) {
			health, bad = mergeQuotaHealth(health, bad, machine, launcher, now, limit.Reset, limit.Error)
		}
		return health, bad
	}
	for _, sess := range limited {
		if !quotaCheckedSince(health, sess.Launcher, sess.QuotaScope(), sess.UpdatedAt) {
			health, bad = mergeQuotaHealth(health, bad, machine, launcher, now, *sess.TurnErrorResetsAt, sess.TurnError)
		}
	}
	return health, bad
}

type accountQuotaKey struct {
	Machine string `json:"machine"`
	Scope   string `json:"scope"`
}

type accountQuotaLimit struct {
	accountQuotaKey
	Launcher string    `json:"launcher"`
	At       time.Time `json:"at"`
	Reset    time.Time `json:"reset"`
	Error    string    `json:"error"`
}

func accountQuotaEvidence(s *proto.Session, now time.Time) bool {
	return s.Agent != "agy" && s.Launcher != "agy" && s.QuotaScope() != "" && s.TurnErrorKind == proto.TurnErrorUsageLimit && s.TurnError != "" &&
		s.TurnErrorResetsAt != nil && s.TurnErrorResetsAt.After(now) && s.TurnErrorResetsAt.Sub(now) <= healthLimitMax
}

func quotaCheckedSince(h LauncherHealth, launcher, scope string, at time.Time) bool {
	return h.State == healthOK && h.Launcher == launcher && h.QuotaScope == scope && !at.After(h.CheckedAt)
}

func mergeQuotaHealth(h LauncherHealth, bad bool, machine, launcher string, now, reset time.Time, reason string) (LauncherHealth, bool) {
	if old, known := h.limitReset(); bad && known && !reset.After(old) {
		return h, true
	}
	return LauncherHealth{Machine: machine, Launcher: launcher, Kind: errKindUsageLimit,
		State: healthFailing, Error: reason, CheckedAt: now, ResetsAt: &reset, Source: healthSourceSession}, true
}

func (s *Service) recordAccountQuota(ctx context.Context, machine string, sessions []proto.Session, now time.Time) {
	targets := make(map[string]healthTarget, len(sessions))
	for _, sess := range sessions {
		if !accountQuotaEvidence(&sess, now) {
			continue
		}
		if _, seen := targets[sess.Launcher]; !seen {
			targets[sess.Launcher] = s.resolveHealthTarget(ctx, machine, sess.Launcher)
		}
	}
	book := &s.health
	book.mu.Lock()
	defer book.mu.Unlock()
	s.healthLoadLocked(ctx)
	changed := false
	for _, sess := range sessions {
		if !accountQuotaEvidence(&sess, now) {
			continue
		}
		key := accountQuotaKey{Machine: machine, Scope: sess.QuotaScope()}
		if current, _ := book.recordFor(machine, sess.Launcher, targets[sess.Launcher]); current != nil && quotaCheckedSince(*current, sess.Launcher, sess.QuotaScope(), sess.UpdatedAt) {
			continue
		}
		previous := book.quotaLimits[key]
		if sess.TurnErrorResetsAt.Before(previous.Reset) ||
			sess.TurnErrorResetsAt.Equal(previous.Reset) && !sess.UpdatedAt.After(previous.At) {
			continue
		}
		book.quotaLimits[key] = accountQuotaLimit{accountQuotaKey: key, Launcher: sess.Launcher, At: sess.UpdatedAt,
			Reset: *sess.TurnErrorResetsAt, Error: textfmt.LauncherErrorSummary(sess.TurnError, 160)}
		changed = true
	}
	if changed {
		maps.DeleteFunc(book.quotaLimits, func(_ accountQuotaKey, limit accountQuotaLimit) bool { return !limit.Reset.After(now) })
		s.healthSaveLocked(ctx)
	}
}

// A provider-wide usage row cannot exclude a known execution account. Preserve
// explicit gateway pool routing and the existing score for unscoped launchers.
func (s *Service) dispatchHeadroom(ctx context.Context, c TierCandidate, scope string, accounts []proto.UsageAccount, machine string, now time.Time, policy string) candidateHeadroom {
	if scope != "" {
		if _, pooled := s.gatewayPoolFor(ctx, machine, c.Launcher); !pooled {
			return candidateHeadroom{}
		}
	}
	return s.candidateHeadroomAtFor(ctx, accounts, machine, c.Launcher, c.Model, now, policy)
}

// quotaExplanation is an observation made at dispatch time. One hub-generated
// sentence is carried into the tool receipt and the clients' task cards.
func (p tierPick) quotaExplanation(lang i18n.Lang, now time.Time) (string, bool) {
	if len(p.Checks) == 0 || len(p.Checks) > 1 && p.Reason == dispatchKept {
		return "", false
	}
	selected := p.Checks[p.Candidate]
	if selected.Available {
		preferred := p.Checks[0]
		if !preferred.quotaReset.After(now) {
			return "", false
		}
		return i18n.T(lang, "assistant-tasks.quota_detour", i18n.Args{
			"selected": quotaLabel(selected), "preferred": quotaLabel(preferred),
			"wait": quotaWait(lang, preferred.quotaReset.Sub(now)),
		}), false
	}

	var earliest time.Time
	for _, c := range p.Checks {
		if c.Available {
			return "", false
		}
		if c.quotaReset.After(now) && (earliest.IsZero() || c.quotaReset.Before(earliest)) {
			earliest = c.quotaReset
		}
	}
	if earliest.IsZero() {
		return "", false
	}
	return i18n.T(lang, "assistant-tasks.quota_no_account", i18n.Args{"wait": quotaWait(lang, earliest.Sub(now))}), true
}

func (s *Service) quotaMachineDetourNote(ctx context.Context, from, to Device, pick *tierPick) string {
	lang := s.lang(ctx)
	check := pick.Checks[pick.Candidate]
	if wait := time.Until(check.quotaReset); wait > 0 {
		return i18n.T(lang, "assistant-tasks.quota_detour", i18n.Args{
			"selected":  quotaLabel(check) + " (" + firstNonEmpty(to.Name, to.ID) + ")",
			"preferred": quotaLabel(check) + " (" + firstNonEmpty(from.Name, from.ID) + ")",
			"wait":      quotaWait(lang, wait),
		})
	}
	return ""
}

func quotaLabel(c tierCandidateCheck) string {
	if c.label != "" && c.label != c.Launcher {
		return c.label + " (" + c.Launcher + ")"
	}
	return c.Launcher
}

func quotaWait(lang i18n.Lang, d time.Duration) string {
	if d.Round(time.Minute) < time.Hour {
		return i18n.T(lang, "assistant-tasks.quota_wait_minutes", i18n.Args{"n": max(1, int(d.Round(time.Minute)/time.Minute))})
	}
	return i18n.T(lang, "assistant-tasks.quota_wait_hours", i18n.Args{"n": int(d.Round(time.Hour) / time.Hour)})
}

// candidateAgentLookup mirrors fitLauncher's managed, last-seen and configured metadata decisions for one inventory.
// An unknown wrapper stays unknown; only real launcher metadata or a named built-in determines the agent.
func (s *Service) candidateAgentLookup(ctx context.Context, machine string, list []proto.Launcher, known bool) func(string) string {
	discovered := make([]ConfiguredLauncher, 0, len(list))
	for _, l := range list {
		discovered = append(discovered, ConfiguredLauncher{Launcher: l})
	}
	agentOf := configuredStartAgentLookup(discovered, s.hello(ctx).Models.Launchers[machine])
	return func(name string) string {
		if agent, err := s.launcherWithoutInventory(ctx, machine, name); agent.agent != "" || err != nil {
			return agent.agent
		}
		if !known {
			return s.lastSeenAgent(ctx, machine, name).agent
		}
		return agentOf(name).agent
	}
}

type hiddenCandidateMetadata struct {
	usable   bool
	agent    string
	launcher proto.Launcher
}

// launcherAvailability judges launchers on one machine the way a start does: its ordinary launcher list read once,
// a hidden launcher probed once (its health check passes: it still starts, #4661), then the launcher's health
// (launcherUnusable). profileCandidateSource and pickTierCandidate share it, so a preset offered, a candidate picked
// and the start that follows agree.
type launcherAvailability struct {
	s          *Service
	machine    string
	loaded     bool
	list       []proto.Launcher
	listKnown  bool
	agentOf    func(string) string
	hidden     []string
	hiddenRows map[string]hiddenCandidateMetadata
}

func (s *Service) availabilityOn(machine string) *launcherAvailability {
	return &launcherAvailability{s: s, machine: machine, hiddenRows: map[string]hiddenCandidateMetadata{}}
}

// check says whether launcher can start on the machine now, why not, and the agent it runs (configured metadata;
// "" unknown).
func (a *launcherAvailability) check(ctx context.Context, launcher string, model ...string) (available bool, reason, agent string) {
	status := a.checkQuota(ctx, launcher, model...)
	return status.available, status.reason, status.agent
}

type launcherAvailabilityResult struct {
	available bool
	reason    string
	agent     string
	label     string
	scope     string
	reset     time.Time
}

func (a *launcherAvailability) checkQuota(ctx context.Context, launcher string, model ...string) launcherAvailabilityResult {
	result := launcherAvailabilityResult{label: launcher}
	if err := a.s.launcherScopeErr(ctx, a.machine, launcher); err != nil {
		result.reason = err.Error()
		return result
	}
	if !a.loaded {
		a.list, a.listKnown = a.s.launchersHere(ctx, a.machine)
		a.agentOf = a.s.candidateAgentLookup(ctx, a.machine, a.list, a.listKnown)
		a.hidden = a.s.hiddenLaunchers(ctx)
		a.loaded = true
	}
	result.agent = a.agentOf(launcher)
	// A hidden launcher is startable when its health check passes; a plain one must be in the machine's list.
	var target proto.Launcher
	index := slices.IndexFunc(a.list, func(l proto.Launcher) bool { return l.Name == launcher })
	has := !a.listKnown || index >= 0
	if index >= 0 {
		target = a.list[index]
	}
	if !has && slices.Contains(a.hidden, launcher) {
		row, probed := a.hiddenRows[launcher]
		if !probed {
			hiddenList, known, usable := a.s.hiddenLauncherInventory(ctx, a.machine, launcher)
			row = hiddenCandidateMetadata{usable: usable, agent: a.s.candidateAgentLookup(ctx, a.machine, hiddenList, known)(launcher)}
			if i := slices.IndexFunc(hiddenList, func(l proto.Launcher) bool { return l.Name == launcher }); i >= 0 {
				row.launcher = hiddenList[i]
			}
			a.hiddenRows[launcher] = row
		}
		has = row.usable
		if has {
			result.agent, target = row.agent, row.launcher
		}
	}
	if a.listKnown && !has {
		result.reason = "this computer has no launcher " + launcher
		return result
	}
	if target.DisplayName != "" {
		result.label = target.DisplayName
	}
	result.scope = target.QuotaScope
	r, bad := a.s.candidateLauncherHealth(ctx, a.machine, launcher, target.QuotaScope)
	if !bad && len(model) > 0 {
		r, bad = a.s.modelQuotaUnavailable(ctx, a.machine, launcher, model[0])
	}
	if bad {
		reason := launcher + " is not available yet"
		if r.Kind == errKindUsageLimit {
			reason += " (usage_limit"
			if note := r.resetNote(); note != "" {
				if r.agyQuota() {
					note = "estimated " + note
				}
				reason += "; " + note
			}
			reason += ")"
		}
		if !r.agyQuota() {
			result.reset, _ = r.limitReset()
		} // AGY estimates must not drive dispatch decisions.
		result.reason = reason
		return result
	}
	result.available = true
	return result
}
