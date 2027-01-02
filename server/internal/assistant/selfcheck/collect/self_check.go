package collect

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy/cardledger"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector/sentstore"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Daily interruption & stagnation self-check summary (read-only aggregation over trailing 24h).
//
// Reuses confirmation_metrics.go, card_ledger (card_layers.go), model_usage.go, purpose_circuit.go,
// standing_authorizations.go, sent_as_user audit rows, and open supervised todos to answer three factual
// operational questions:
//   1. How many times did the human intervene in the last 24h, and why?
//   2. Which approval type, background model purpose, or stalled task repeated/failed the most?
//   3. What concrete rule or config action is recommended (strictly factual, never suggesting send-as-user or 1:1 DM auto-approval)?

const (
	// DefaultHours is the window the report and daily brief use.
	DefaultHours = 24
	// MaxHours is the widest window the HTTP route accepts.
	MaxHours                 = 168
	selfCheckTopLimit        = selfcheck.TopLimit
	selfCheckBotRepeatMin    = 2
	selfCheckRecMaxPerBucket = selfcheck.RecMaxPerBucket
)

// selfCheckSentAsUserArchiveStore is the sent-as-user audit partition bot candidates read.
type selfCheckSentAsUserArchiveStore interface {
	SentAsUsersForArchive(ctx context.Context, connector string, since, until time.Time) ([]connectorwire.SentAsUser, error)
}

// northStarStore is the full readout capability the root required before preferring NorthStarCards. Keep every
// method: a store that only implements the card query must keep falling back to confirmation counts exactly as before.
type northStarStore interface {
	Setting(context.Context, string, any) (bool, error)
	NorthStarCards(context.Context, time.Time, time.Time) ([]db.NorthStarCard, error)
	WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error)
}

// confirmationStore likewise keeps the root's complete capability set for the fallback decision.
type confirmationStore interface {
	MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error
	MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error
	ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error)
}

func (c *Component) settingsFacts(ctx context.Context) SettingsFacts {
	if c.host.HubPresent() {
		return c.host.Settings(ctx)
	}
	return c.host.SettingsLastGood(ctx)
}

func (c *Component) loadTodos(ctx context.Context) error { return c.todos.Load(ctx) }

// SettingsLocation is the resolved owner time zone the HTTP route anchors the report to.
func (c *Component) SettingsLocation(ctx context.Context) *time.Location {
	return c.settingsFacts(ctx).Location()
}

// At builds the read-only self-check summary over the trailing half-open window [since, until),
// including observational 24h/7d throughput metrics.
func (c *Component) At(ctx context.Context, now time.Time, loc *time.Location, lang i18n.Lang, windowHours int) assistantwire.SelfCheckReport {
	return c.AtOpts(ctx, now, loc, lang, windowHours, true)
}

// AtOpts is At with the observational sections optionally omitted (daily ledger and briefing).
func (c *Component) AtOpts(ctx context.Context, now time.Time, loc *time.Location, lang i18n.Lang, windowHours int, includeThroughput bool) assistantwire.SelfCheckReport {
	h := c.host
	if loc == nil {
		loc = time.UTC
	}
	if lang == "" {
		if h.HubPresent() {
			lang = h.Lang(ctx)
		} else {
			lang = i18n.Default
		}
	}
	if windowHours <= 0 {
		windowHours = DefaultHours
	}
	if windowHours > MaxHours {
		windowHours = MaxHours
	}
	// Align to Postgres timestamptz microsecond precision so half-open bounds and usage span
	// boundaries never collapse to duplicate timestamps on sub-microsecond instants.
	until := now.UTC().Truncate(time.Microsecond)
	since := until.Add(-time.Duration(windowHours) * time.Hour)

	rep := assistantwire.SelfCheckReport{
		WindowHours: windowHours,
		Since:       since,
		Until:       until,
		Language:    string(lang),
		Interventions: assistantwire.SelfCheckInterventions{
			ByCategory: []assistantwire.SelfCheckCategoryCount{},
		},
		Hotspots: assistantwire.SelfCheckHotspots{
			TopManualApprovals: []assistantwire.SelfCheckCategoryCount{},
			FailingPurposes:    []assistantwire.SelfCheckPurposeFailure{},
			StalledTasks: assistantwire.SelfCheckStalledSummary{
				Samples: []assistantwire.SelfCheckStalledTask{},
			},
		},
		Recommendations: []assistantwire.SelfCheckRecommendation{},
		Lines:           []string{},
	}

	nsCards, nsLoaded := c.collectInterventions(ctx, &rep, since, until, loc)
	rep.Hotspots.FailingPurposes = c.collectPurposes(ctx, until, windowHours)
	rep.Hotspots.StalledTasks = c.collectStalled(ctx, until)
	botCandidates := c.collectBotCandidates(ctx, since, until)
	autoReviewBlocked, autoReviewMode := c.collectAutoReviewBlocked(ctx, since, until)
	if includeThroughput {
		reuse7d := nsLoaded && windowHours == throughputDays*24
		rep.Throughput = c.collectThroughput(ctx, until, loc, nsCards, reuse7d)
		if h.HubPresent() {
			rep.AutopullStatus = h.AutopullStatus(ctx, until)
		}
		rep.InstructionBloat = c.instructionBloat(ctx)
		rep.RuleAudit = c.reports.RuleAudit(ctx, since, until)
	}
	rep.Recommendations = selfcheck.BuildRecommendations(
		lang, &rep, botCandidates, autoReviewBlocked, autoReviewMode,
		models.PurposeCircuitMinSamples, models.PurposeCircuitFailNum, models.PurposeCircuitFailDen,
	)
	rep.Lines = selfcheck.RenderLines(lang, rep, selfcheck.ConfirmationKind)
	return rep
}

func (c *Component) collectInterventions(ctx context.Context, rep *assistantwire.SelfCheckReport, since, until time.Time, loc *time.Location) ([]db.NorthStarCard, bool) {
	h := c.host
	// Postgres confirmation/north-star queries use inclusive <= $2 on microsecond timestamptz; subtract 1µs for [since, until).
	inclusiveUntil := until.Add(-time.Microsecond)
	if inclusiveUntil.Before(since) {
		inclusiveUntil = since
	}

	st := h.Store()
	loaded := false
	var nsCards []db.NorthStarCard

	// Prefer NorthStarCards as the single source of truth so Manual/AutoAuthorized totals and ByCategory are computed
	// from the exact same probeDir-filtered half-open [since, until) card set.
	if nsStore, hasNS := st.(northStarStore); hasNS {
		cards, err := nsStore.NorthStarCards(ctx, since, inclusiveUntil)
		if err != nil {
			h.Logf("self_check: north star cards: %v", err)
		} else {
			loaded = true
			nsCards = cards
			inWindow := func(t *time.Time) bool { return t != nil && !t.Before(since) && t.Before(until) }
			grouped := map[string]*assistantwire.SelfCheckCategoryCount{}
			for _, card := range cards {
				if northstar.ProbeDir(card.Cwd) {
					continue
				}
				manual := inWindow(card.UserNotifiedAt)
				auto := inWindow(card.AutoAuthorizedAt)
				if !manual && !auto {
					continue
				}
				cat := strings.TrimSpace(card.ToolName)
				if cat == "" {
					cat = cmp.Or(card.Kind, "unknown")
				}
				entry := grouped[cat]
				if entry == nil {
					entry = &assistantwire.SelfCheckCategoryCount{Category: cat, Kind: selfcheck.ApprovalKind(card.Kind)}
					grouped[cat] = entry
				}
				if manual {
					rep.Interventions.Manual++
					entry.Manual++
				}
				if auto {
					rep.Interventions.AutoAuthorized++
					entry.AutoAuthorized++
				}
			}
			byCat := make([]assistantwire.SelfCheckCategoryCount, 0, len(grouped))
			for _, entry := range grouped {
				byCat = append(byCat, *entry)
			}
			selfcheck.FinalizeCategories(rep, byCat)
		}
	}

	if !loaded {
		confStore, hasConf := st.(confirmationStore)
		if !hasConf {
			rep.Interventions.Unknown = true
		} else {
			rows, err := confStore.ConfirmationCounts(ctx, since, inclusiveUntil)
			if err != nil {
				h.Logf("self_check: confirmation counts: %v", err)
				rep.Interventions.Unknown = true
			} else {
				byKind := map[string]*assistantwire.SelfCheckCategoryCount{}
				for _, row := range rows {
					rep.Interventions.Manual += row.UserNotified
					rep.Interventions.AutoAuthorized += row.AutoAuthorized
					k := cmp.Or(row.Kind, "unknown")
					entry := byKind[k]
					if entry == nil {
						entry = &assistantwire.SelfCheckCategoryCount{Category: k, Kind: selfcheck.ApprovalKind(k)}
						byKind[k] = entry
					}
					entry.Manual += row.UserNotified
					entry.AutoAuthorized += row.AutoAuthorized
				}
				byCat := make([]assistantwire.SelfCheckCategoryCount, 0, len(byKind))
				for _, entry := range byKind {
					byCat = append(byCat, *entry)
				}
				selfcheck.FinalizeCategories(rep, byCat)
			}
		}
	}

	// Card ledger counts across the local date(s) overlapping [since, until).
	daySet := map[string]bool{}
	endDay := feedwindow.DayStart(until.Add(-time.Nanosecond).In(loc))
	for d := feedwindow.DayStart(since.In(loc)); !d.After(endDay); d = d.AddDate(0, 0, 1) {
		daySet[d.Format(time.DateOnly)] = true
		if len(daySet) >= cardledger.Days {
			break
		}
	}
	bugSources := map[string]int{}
	for day := range daySet {
		rows, ok := c.reports.CardsOnChecked(ctx, day)
		if !ok {
			rep.Interventions.CardsUnknown = true
			rep.Interventions.CardsPushed = 0
			rep.Interventions.CardsHeld = 0
			rep.Interventions.CardBugs = 0
			rep.Interventions.TopCardBug = ""
			rep.Interventions.TopCardBugN = 0
			return nsCards, loaded
		}
		tally := cardpolicy.TallyLedger(rows, cardpolicy.CategoryOf)
		rep.Interventions.CardsPushed += tally.Total
		rep.Interventions.CardsHeld += tally.Held
		rep.Interventions.CardBugs += tally.ByKind[cardpolicy.LedgerCatNone]
		for src, n := range tally.Bugs {
			bugSources[src] += n
		}
	}
	for src, n := range bugSources {
		if n > rep.Interventions.TopCardBugN || (n == rep.Interventions.TopCardBugN && (rep.Interventions.TopCardBug == "" || src < rep.Interventions.TopCardBug)) {
			rep.Interventions.TopCardBug = src
			rep.Interventions.TopCardBugN = n
		}
	}
	return nsCards, loaded
}

func (c *Component) collectPurposes(ctx context.Context, until time.Time, windowHours int) []assistantwire.SelfCheckPurposeFailure {
	h := c.host
	byPurpose := map[string]assistantwire.SelfCheckPurposeFailure{}
	liveHealthy := map[string]bool{}

	for _, snap := range c.reports.PurposeHealthSnapshots() {
		if snap.State == assistantwire.PurposeCircuitClosed && snap.WindowCalls >= models.PurposeCircuitMinSamples && snap.WindowFailures == 0 {
			liveHealthy[snap.Purpose] = true
			continue
		}
		if snap.WindowFailures == 0 && snap.TotalFailures == 0 && snap.State == assistantwire.PurposeCircuitClosed {
			continue
		}
		calls := int64(snap.WindowCalls)
		failures := int64(snap.WindowFailures)
		rate := snap.FailureRate
		if calls == 0 && snap.TotalCalls > 0 {
			calls = snap.TotalCalls
			failures = snap.TotalFailures
			rate = float64(failures) / float64(calls)
		}
		cand := assistantwire.SelfCheckPurposeFailure{
			Purpose:        snap.Purpose,
			Provider:       snap.Provider,
			Model:          snap.Model,
			Calls:          calls,
			Failures:       failures,
			FailureRate:    rate,
			CircuitState:   snap.State,
			ActiveFallback: snap.ActiveFallback,
		}
		if prev, ok := byPurpose[snap.Purpose]; !ok || selfcheck.PurposeFailureMoreSevere(cand, prev) {
			byPurpose[snap.Purpose] = cand
		}
	}

	days := max(2, (windowHours+23)/24+1)
	if usageMap, available, err := c.reports.ModelUsageByPurpose(ctx, until, days); available {
		if err != nil {
			h.Logf("self_check: model usage: %v", err)
		} else {
			for purpose, u := range usageMap {
				if u.Calls <= 0 || u.Failures <= 0 {
					continue
				}
				// If the current live binding has already proven healthy (>= minSamples with 0 failures),
				// do not resurrect stale pre-switch DB failures from a previously replaced provider.
				if liveHealthy[purpose] {
					continue
				}
				rate := float64(u.Failures) / float64(u.Calls)
				existing, exists := byPurpose[purpose]
				if !exists {
					byPurpose[purpose] = assistantwire.SelfCheckPurposeFailure{
						Purpose:      purpose,
						Calls:        u.Calls,
						Failures:     u.Failures,
						FailureRate:  rate,
						CircuitState: assistantwire.PurposeCircuitClosed,
					}
					continue
				}
				// Preserve live tripped window stats when circuit is open/half-open; when adopting larger cross-provider
				// DB totals on a closed entry, clear Provider/Model so older failures are never misattributed.
				if existing.CircuitState == assistantwire.PurposeCircuitClosed && u.Calls > existing.Calls {
					existing.Provider = ""
					existing.Model = ""
					existing.Calls = u.Calls
					existing.Failures = u.Failures
					existing.FailureRate = rate
					byPurpose[purpose] = existing
				}
			}
		}
	}

	out := make([]assistantwire.SelfCheckPurposeFailure, 0, len(byPurpose))
	for _, item := range byPurpose {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b assistantwire.SelfCheckPurposeFailure) int {
		if selfcheck.PurposeFailureMoreSevere(a, b) {
			return -1
		}
		if selfcheck.PurposeFailureMoreSevere(b, a) {
			return 1
		}
		return strings.Compare(a.Purpose, b.Purpose)
	})
	if len(out) > selfCheckTopLimit {
		out = out[:selfCheckTopLimit]
	}
	return out
}

func (c *Component) collectStalled(ctx context.Context, now time.Time) assistantwire.SelfCheckStalledSummary {
	h := c.host
	summary := assistantwire.SelfCheckStalledSummary{Samples: []assistantwire.SelfCheckStalledTask{}}
	if err := c.loadTodos(ctx); err != nil {
		h.Logf("self_check: load todos: %v", err)
		summary.Unknown = true
		return summary
	}
	for _, t := range c.todos.Stalled() {
		var stalledState assistantwire.StalledTodoState
		switch t.State() {
		case todobook.ReviewParked:
			summary.Parked++
			stalledState = assistantwire.StalledStateParked
		case todobook.ReviewNeedsUser:
			summary.NeedsUser++
			stalledState = assistantwire.StalledStateNeedsUser
		case todobook.ReviewPending:
			summary.PendingReview++
			continue
		}
		ageHours := 0
		if since := t.Since(); !since.IsZero() && now.After(since) {
			ageHours = int(now.Sub(since) / time.Hour)
		}
		summary.Samples = append(summary.Samples, assistantwire.SelfCheckStalledTask{
			TodoID:   wireids.TodoID(t.ID()),
			Title:    textfmt.Clip(textfmt.OneLine(t.Title()), 60),
			State:    stalledState,
			AgeHours: ageHours,
		})
	}

	summary.Total = summary.Parked + summary.NeedsUser
	summary.Unattended, summary.Unassigned = c.todos.UnattendedCounts(ctx)
	slices.SortFunc(summary.Samples, func(a, b assistantwire.SelfCheckStalledTask) int {
		return cmp.Or(b.AgeHours-a.AgeHours, strings.Compare(string(a.TodoID), string(b.TodoID)))
	})
	if len(summary.Samples) > selfCheckTopLimit {
		summary.Samples = summary.Samples[:selfCheckTopLimit]
	}
	return summary
}

// verifyBotGroupCandidate performs a fail-closed read-only check via AppInbox to ensure target is an active,
// visibility-permitted group chat (never a 1:1 bot_dm/owner_dm, disabled, or excluded chat) for bot-identity sends.
func (c *Component) verifyBotGroupCandidate(ctx context.Context, channel, target string) bool {
	if !c.host.HubPresent() {
		return false
	}
	options := c.host.OutboundOptions(ctx, channel, target)
	sender, ok := outboundvoice.CompositeBotOption(options, target)
	return ok && sender.Connector == channel
}

// Existing sent-as-user rows and summaries share this archive partition.
const selfCheckBotArchive = "larkcli"

// collectBotCandidates finds strictly verified bot-channel group targets (identity=bot,
// let_through.kind=card, outcome=sent|already_delivered, non-recalled, verified active group scope) manually approved
// >= selfCheckBotRepeatMin times in [since, until) without an existing standing authorization.
// Owner-identity (send-as-user) rows and 1:1 DMs are ALWAYS excluded.
func (c *Component) collectBotCandidates(ctx context.Context, since, until time.Time) []selfcheck.BotRuleCandidate {
	h := c.host
	st, ok := h.Store().(selfCheckSentAsUserArchiveStore)
	if !ok {
		if ss := sentstore.StoreOf(h.Store()); ss != nil {
			st, ok = ss, true
		}
	}
	if !ok {
		return nil
	}
	// Read the historical channel partition. Each row and the current
	// prepared sender must independently qualify for a recommendation.
	rows, err := st.SentAsUsersForArchive(ctx, selfCheckBotArchive, since, until)
	if err != nil {
		h.Logf("self_check: sent_as_user: %v", err)
		return nil
	}
	type key struct {
		target   string
		scenario string
	}
	counts := map[key]int{}
	for _, row := range rows {
		if chat, scenario, ok := outboundvoice.SelfCheckBotRuleCandidate(row, since, until); ok {
			counts[key{target: chat, scenario: scenario}]++
		}
	}

	var preverified []selfcheck.BotRuleCandidate
	for k, n := range counts {
		if n < selfCheckBotRepeatMin {
			continue
		}
		grant, err := standing.MatchMessage(ctx, h, selfCheckBotArchive, k.target, k.scenario, "bot")
		if err != nil || grant != nil {
			continue
		}
		preverified = append(preverified, selfcheck.NewBotRuleCandidate(selfCheckBotArchive, k.target, k.scenario, n))
	}
	slices.SortFunc(preverified, func(a, b selfcheck.BotRuleCandidate) int {
		return cmp.Or(b.Count()-a.Count(), strings.Compare(a.Target(), b.Target()), strings.Compare(a.Scenario(), b.Scenario()))
	})

	verifiedGroup := map[string]bool{}
	var out []selfcheck.BotRuleCandidate
	for _, cand := range preverified {
		allowed, checked := verifiedGroup[cand.Target()]
		if !checked {
			allowed = c.verifyBotGroupCandidate(ctx, cand.Channel(), cand.Target())
			verifiedGroup[cand.Target()] = allowed
		}
		if !allowed {
			continue
		}
		out = append(out, cand)
		if len(out) >= selfCheckRecMaxPerBucket {
			break
		}
	}
	return out
}

// collectAutoReviewBlocked counts hidden independent reviews that fast-failed due to unapprovable permission
// blocking or auto-mode degradation within [since, until) while agents.review is still enabled on a non-bypass mode.
// Strictly fail-open and low-noise: returns (0, "") when agents.review is off, already on bypassPermissions, todos
// cannot be loaded, no recent permission-blocked fast-fail occurred, or a newer successful review (autoClean or
// autoBlocking) completed after the latest blocked failure in the same window.
func (c *Component) collectAutoReviewBlocked(ctx context.Context, since, until time.Time) (int, string) {
	h := c.host
	if !h.HubPresent() {
		return 0, ""
	}
	target := h.ReviewTarget(ctx)
	mode := target.Permission
	if !target.Configured || mode == proto.ModeBypass {
		return 0, ""
	}
	if err := c.loadTodos(ctx); err != nil {
		return 0, ""
	}
	count := 0
	var latestBlocked, latestSuccess time.Time
	for _, r := range c.todos.ReviewsEndedIn(since, until) {
		switch {
		case r.State == reviewStateFailed && codereview.IsAutoReviewPermissionBlockError(r.Error):
			count++
			if r.EndedAt.After(latestBlocked) {
				latestBlocked = *r.EndedAt
			}
		case r.State == reviewStateClean || r.State == reviewStateBlocking:
			if r.EndedAt.After(latestSuccess) {
				latestSuccess = *r.EndedAt
			}
		}
	}
	if count == 0 || (!latestSuccess.IsZero() && latestSuccess.After(latestBlocked)) {
		return 0, ""
	}
	return count, mode
}

const (
	reviewStateFailed   = "failed"
	reviewStateClean    = "clean"
	reviewStateBlocking = "blocking"
)

// ReportText returns the daily self-check block appended quietly to the once-a-day card ledger digest
// (reportCardLedger); empty when there are no actionable findings to report.
func (c *Component) ReportText(ctx context.Context, now time.Time) string {
	rep := c.AtOpts(ctx, now, c.host.Location(ctx), c.host.Lang(ctx), DefaultHours, false)
	if !rep.Actionable() {
		return ""
	}
	return strings.Join(rep.Lines, "\n")
}

// BriefLines returns concise highlight lines for the daily briefing's confirmation section only when
// notable operational issues exist (tripped/failing background model, stalled tasks, or a bot standing-rule candidate).
func (c *Component) BriefLines(ctx context.Context, lang i18n.Lang, now time.Time, loc *time.Location) []string {
	h := c.host
	if loc == nil {
		loc = h.Location(ctx)
	}
	rep := c.AtOpts(ctx, now, loc, lang, DefaultHours, false)
	var out []string
	for _, fp := range rep.Hotspots.FailingPurposes {
		tripped := fp.CircuitState == assistantwire.PurposeCircuitOpen || fp.CircuitState == assistantwire.PurposeCircuitHalfOpen
		highRate := fp.Calls >= models.PurposeCircuitMinSamples && fp.Failures*models.PurposeCircuitFailDen > fp.Calls*models.PurposeCircuitFailNum
		if !tripped && !highRate {
			continue
		}
		if fp.ActiveFallback != "" {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_purpose_fallback", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": northstar.Percent(fp.FailureRate), "fallback": fp.ActiveFallback,
			}))
		} else {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_purpose_tripped", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": northstar.Percent(fp.FailureRate), "state": selfcheck.CircuitLabel(lang, fp.CircuitState),
			}))
		}
		break
	}
	if st := rep.Hotspots.StalledTasks; !st.Unknown && st.Total > 0 {
		out = append(out, i18n.T(lang, "assistant-self_check.brief_stalled", i18n.Args{
			"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
		}))
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecStandingAuthBot {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_bot_rule", i18n.Args{
				"channel":  selfCheckBotArchive,
				"target":   rec.Target,
				"scenario": selfcheck.ScenarioLabel(lang, rec.Scenario),
				"count":    rec.Count,
				"hours":    rep.WindowHours,
			}))
			break
		}
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecAutoReviewBlocked {
			if !h.HubPresent() {
				break
			}
			cfg := h.ReviewConfig(ctx)
			mode := cfg.PermissionMode()
			if !cfg.On() || mode == proto.ModeBypass {
				break
			}
			out = append(out, i18n.T(lang, "assistant-self_check.brief_auto_review_blocked", i18n.Args{
				"count": rec.Count,
				"mode":  mode,
				"hours": rep.WindowHours,
			}))
			break
		}
	}
	return out
}

// ParseHours validates the HTTP hours query, returning false for a malformed or out-of-range value.
func ParseHours(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultHours, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > MaxHours {
		return 0, false
	}
	return n, true
}
