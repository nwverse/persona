package collect

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices/usagestore"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

// Read-only, fail-open 24h & 7d throughput metrics attached to GET /api/v1/assistant/self-check.
//
// Aggregates four observational signals from existing tables without adding storage or affecting
// SelfCheckReport.Actionable():
//   1. Token & turn throughput (machine_usage via db.UsageSpans; turns are model requests), split
//      deterministically by machine and engine.
//   2. Daytime vs nighttime turn and token share in the owner's timezone, aligned with configured
//      todos_v2_quiet_hours (falling back to 23:00-08:59 local when unset or invalid).
//   3. Concurrent active worker watermark (O(N log N) sweep-line over bounded session_work_events intervals +
//      5-minute worker state samples + decorated reachable live active workers when available).
//   4. Human interventions per 1,000 turns (NorthStarCards / ConfirmationCounts over total turns, safe 0 on zero turns).

const (
	throughputTopLimit = 16
	throughputDays     = 7
	throughputTimeout  = 8 * time.Second
	workerOpenCap      = 2 * time.Hour
	defaultNightWindow = "23:00-08:59"
	methodFsStat       = "fs.stat"
	methodFileRead     = "file.read"
)

var defaultQuietWindow, _ = settings.ParseQuietHours("23:00-09:00")

var workerEventKinds = []string{
	"sample",
	"resumed",
	"continued",
	"limit_continued",
	"woke",
	"triaged",
	"failed",
	"withdrawn",
}

type selfCheckUsageSpanStore interface {
	UsageSpans(ctx context.Context, bounds []time.Time, by usagestore.UsageBy) ([]usagestore.UsageSpan, error)
}

type selfCheckWorkEventStore interface {
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
}

type todoRepositoryBatchStore interface {
	ListTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
}

type workspaceBoardStore interface {
	WorkspaceBoard(context.Context) (workspaceboard.State, error)
	SaveWorkspaceBoard(context.Context, int64, workspaceboard.State) (workspaceboard.State, error)
	ListWorkspaceSnapshots(context.Context) ([]db.WorkspaceSnapshotRow, error)
	SaveWorkspaceSnapshot(context.Context, string, json.RawMessage) error
}

type workerInterval struct {
	start time.Time
	end   time.Time
}

// collectThroughput gathers observational 24h and 7d throughput metrics anchored at until in loc.
// Strictly read-only, bounded by throughputTimeout, and fail-open: returns nil when ctx is canceled
// or no underlying database sub-source is available or succeeds (even when live Devices is configured).
func (c *Component) collectThroughput(
	ctx context.Context,
	until time.Time,
	loc *time.Location,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) *assistantwire.SelfCheckThroughput {
	if ctx.Err() != nil {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, throughputTimeout)
	defer cancel()

	if loc == nil {
		loc = time.UTC
	}
	// Truncate to Postgres timestamptz microsecond resolution so span boundaries and inclusive -1µs clamps
	// never collapse to duplicate timestamps when now has sub-microsecond nanoseconds.
	until = until.UTC().Truncate(time.Microsecond)
	win24hStart := until.Add(-24 * time.Hour)
	win7dStart := until.Add(-throughputDays * 24 * time.Hour)

	nightWindowLabel, nightWin := resolveNightWindow(c.settingsFacts(tctx))
	out := &assistantwire.SelfCheckThroughput{
		Timezone:    loc.String(),
		NightWindow: nightWindowLabel,
		ByMachine:   []assistantwire.SelfCheckMachineThroughput{},
		ByEngine:    []assistantwire.SelfCheckEngineThroughput{},
	}

	usageHasData, usageComplete := c.collectUsageThroughput(tctx, out, win7dStart, win24hStart, until, loc, nightWin)
	workersHistoryOK := c.collectWorkerConcurrency(tctx, out, win7dStart, win24hStart, until)
	interventionsOK := c.collectThroughputInterventions(tctx, out, win7dStart, win24hStart, until, prefetched7dCards, hasPrefetched7dCards)
	eff := c.collectEfficiency(tctx, win7dStart, win24hStart, until, out.TotalTokens7d, !usageComplete)
	effHasSignal := selfcheck.HasEfficiencySignal(eff)

	if !usageHasData && !workersHistoryOK && !interventionsOK && !effHasSignal {
		return nil
	}
	out.UsageUnknown = !usageComplete
	out.WorkersUnknown = !workersHistoryOK
	out.InterventionsUnknown = !interventionsOK
	out.Efficiency = eff

	if usageHasData && interventionsOK {
		out.InterventionsPer1kTurns24h = selfcheck.FiniteRatePer1k(out.HumanInterventions24h, out.TotalTurns24h)
		out.InterventionsPer1kTurns7d = selfcheck.FiniteRatePer1k(out.HumanInterventions7d, out.TotalTurns7d)
	}
	return out
}

// collectUsageThroughput queries machine_usage spans aligned to local clock hours so one bounded
// 7d read yields exact 24h/7d totals, per-machine/per-engine splits, and daytime/nighttime shares.
// Returns (hasData, complete): if UsageByMachine succeeds but UsageByAgent fails or ctx cancels, hasData is
// true (retaining totals and machine splits) while complete is false so UsageUnknown is set honestly.
func (c *Component) collectUsageThroughput(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	loc *time.Location,
	nightWin settings.QuietWindow,
) (hasData, complete bool) {
	h := c.host
	if ctx.Err() != nil {
		return false, false
	}
	uStore, ok := h.Store().(selfCheckUsageSpanStore)
	if !ok {
		if resolved := usagestore.StoreOf(h.Store()); resolved != nil {
			uStore, ok = resolved, true
		}
	}
	if !ok {
		return false, false
	}
	bounds := buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until, loc, nightWin)
	if len(bounds) < 2 {
		return false, false
	}
	spanCount := len(bounds) - 1

	machineSpans, err := uStore.UsageSpans(ctx, bounds, usagestore.UsageByMachine)
	if err != nil {
		h.Logf("self_check: throughput usage by machine: %v", err)
		return false, false
	}
	if ctx.Err() != nil {
		return false, false
	}

	byMachine := map[string]*assistantwire.SelfCheckMachineThroughput{}
	for _, sp := range machineSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		spanStart := bounds[sp.Span]
		in24h := !spanStart.Before(win24hStart)
		day := !nightWin.Contains(spanStart.In(loc))

		out.TotalTokens7d += tok
		out.TotalTurns7d += turns
		if day {
			out.DayNight7d.DayTokens += tok
			out.DayNight7d.DayTurns += turns
		} else {
			out.DayNight7d.NightTokens += tok
			out.DayNight7d.NightTurns += turns
		}
		if in24h {
			out.TotalTokens24h += tok
			out.TotalTurns24h += turns
			if day {
				out.DayNight24h.DayTokens += tok
				out.DayNight24h.DayTurns += turns
			} else {
				out.DayNight24h.NightTokens += tok
				out.DayNight24h.NightTurns += turns
			}
		}

		machineKey := selfcheck.NormalizeMachineID(string(sp.Machine))
		entry := byMachine[machineKey]
		if entry == nil {
			machineName := ""
			if machineKey != "" && machineKey != "unknown" {
				if name, ok := c.fleet.FleetMachineName(machineKey); ok {
					machineName = strings.TrimSpace(name)
				}
			}
			entry = &assistantwire.SelfCheckMachineThroughput{
				MachineID:   wireids.MachineID(machineKey),
				MachineName: machineName,
			}
			byMachine[machineKey] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}

	out.AvgDailyTokens7d = out.TotalTokens7d / throughputDays
	selfcheck.FinalizeDayNightSplit(&out.DayNight24h)
	selfcheck.FinalizeDayNightSplit(&out.DayNight7d)

	machines := make([]assistantwire.SelfCheckMachineThroughput, 0, len(byMachine))
	for _, entry := range byMachine {
		machines = append(machines, *entry)
	}
	slices.SortFunc(machines, func(a, b assistantwire.SelfCheckMachineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(string(a.MachineID), string(b.MachineID)),
		)
	})
	if len(machines) > throughputTopLimit {
		machines = machines[:throughputTopLimit]
	}
	out.ByMachine = machines

	if ctx.Err() != nil {
		return true, false
	}
	agentSpans, err := uStore.UsageSpans(ctx, bounds, usagestore.UsageByAgent)
	if err != nil {
		h.Logf("self_check: throughput usage by engine: %v", err)
		return true, false
	}
	if ctx.Err() != nil {
		return true, false
	}
	byEngine := map[string]*assistantwire.SelfCheckEngineThroughput{}
	for _, sp := range agentSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		in24h := !bounds[sp.Span].Before(win24hStart)
		engine := selfcheck.NormalizeEngine(sp.Agent)
		entry := byEngine[engine]
		if entry == nil {
			entry = &assistantwire.SelfCheckEngineThroughput{Engine: engine}
			byEngine[engine] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}
	engines := make([]assistantwire.SelfCheckEngineThroughput, 0, len(byEngine))
	for _, entry := range byEngine {
		engines = append(engines, *entry)
	}
	slices.SortFunc(engines, func(a, b assistantwire.SelfCheckEngineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(a.Engine, b.Engine),
		)
	})
	if len(engines) > throughputTopLimit {
		engines = engines[:throughputTopLimit]
	}
	out.ByEngine = engines
	return true, true
}

// collectWorkerConcurrency computes 24h & 7d peak concurrent active workers from session_work_events
// and reads the live instantaneous active worker count from reachable fleet machines. Returns true ONLY when
// historical work-events could be read (decoupled from live Devices presence so DB errors are never masked).
func (c *Component) collectWorkerConcurrency(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
) bool {
	h := c.host
	if ctx.Err() != nil {
		return false
	}
	if currentActive, liveOK := c.currentActiveWorkers(ctx); liveOK {
		out.CurrentActiveWorkers = currentActive
	}

	evStore, ok := h.Store().(selfCheckWorkEventStore)
	if !ok {
		return false
	}
	queryStart := win7dStart.Add(-workerOpenCap)
	inclusiveUntil := selfcheck.InclusiveUntil(queryStart, until)
	events, err := evStore.WorkEventsBetween(ctx, queryStart, inclusiveUntil, workerEventKinds)
	if err != nil {
		h.Logf("self_check: throughput work events: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}

	intervals := buildWorkerIntervals(events, until)
	sweepPeak24h := peakConcurrentIntervals(intervals, win24hStart, until)
	sweepPeak7d := peakConcurrentIntervals(intervals, win7dStart, until)

	var samplePeak24h, samplePeak7d int
	for _, e := range events {
		if e.Kind != "sample" || e.At.Before(win7dStart) || !e.At.Before(until) {
			continue
		}
		w := selfcheck.WorkEventInt(e.Detail, proto.StateWorking)
		if w > samplePeak7d {
			samplePeak7d = w
		}
		if !e.At.Before(win24hStart) && w > samplePeak24h {
			samplePeak24h = w
		}
	}

	out.PeakConcurrentWorkers24h = max(sweepPeak24h, samplePeak24h, out.CurrentActiveWorkers)
	out.PeakConcurrentWorkers7d = max(sweepPeak7d, samplePeak7d, out.PeakConcurrentWorkers24h)
	return true
}

func (c *Component) collectThroughputInterventions(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) bool {
	h := c.host
	if ctx.Err() != nil {
		return false
	}
	countCards := func(cards []db.NorthStarCard) {
		for _, card := range cards {
			if northstar.ProbeDir(card.Cwd) || card.UserNotifiedAt == nil {
				continue
			}
			at := *card.UserNotifiedAt
			if at.Before(win7dStart) || !at.Before(until) {
				continue
			}
			out.HumanInterventions7d++
			if !at.Before(win24hStart) {
				out.HumanInterventions24h++
			}
		}
	}
	if hasPrefetched7dCards {
		countCards(prefetched7dCards)
		return true
	}

	st := h.Store()
	inclusiveUntil := selfcheck.InclusiveUntil(win7dStart, until)

	if nsStore, ok := st.(northStarStore); ok {
		cards, err := nsStore.NorthStarCards(ctx, win7dStart, inclusiveUntil)
		if err != nil {
			h.Logf("self_check: throughput north star cards: %v", err)
		} else if ctx.Err() == nil {
			countCards(cards)
			return true
		}
	}

	if ctx.Err() != nil {
		return false
	}
	confStore, ok := st.(confirmationStore)
	if !ok {
		return false
	}
	inclusiveUntil24h := selfcheck.InclusiveUntil(win24hStart, until)
	rows24h, err := confStore.ConfirmationCounts(ctx, win24hStart, inclusiveUntil24h)
	if err != nil {
		h.Logf("self_check: throughput confirmation counts 24h: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	rows7d, err := confStore.ConfirmationCounts(ctx, win7dStart, inclusiveUntil)
	if err != nil {
		h.Logf("self_check: throughput confirmation counts 7d: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	for _, r := range rows24h {
		out.HumanInterventions24h += max(r.UserNotified, 0)
	}
	for _, r := range rows7d {
		out.HumanInterventions7d += max(r.UserNotified, 0)
	}
	if out.HumanInterventions7d < out.HumanInterventions24h {
		out.HumanInterventions7d = out.HumanInterventions24h
	}
	return true
}

// currentActiveWorkers counts currently working non-assistant, non-hidden, non-archived agent sessions across
// reachable fleet machines using the decorated listed sessions (aligning with sampleWork and machines_list.go).
func (c *Component) currentActiveWorkers(ctx context.Context) (count int, known bool) {
	h := c.host
	devs, present := c.fleet.FleetSummaries()
	if !present || ctx.Err() != nil {
		return 0, false
	}
	seen := map[[2]string]bool{}
	for _, d := range devs {
		if ctx.Err() != nil {
			break
		}
		if !d.Reachable {
			continue
		}
		if listed, ok := c.fleet.DeviceShown(d.ID); ok && !listed {
			continue
		}
		list, err := c.fleet.ListedSessions(ctx, d.ID)
		if err != nil {
			h.Logf("self_check: throughput listed sessions %s: %v", d.ID, err)
			continue
		}
		for _, sess := range list {
			if sess.HiddenByDirectory() || sess.Assistant || sess.Archived || sess.State != proto.StateWorking {
				continue
			}
			k := [2]string{d.ID, sess.SessionID}
			if !seen[k] {
				seen[k] = true
				count++
			}
		}
	}
	return count, true
}

// buildWorkerIntervals pairs per-session start and end work events into bounded, per-session non-overlapping
// intervals up to until. Every interval — both explicitly closed and unclosed — is capped at
// workerOpenCap so a missed turn-end event (triage disabled, settle-window restart, or delayed
// withdrawn) can never fabricate multi-day synthetic concurrency spikes across the 7d or 24h windows.
func buildWorkerIntervals(events []db.WorkEvent, until time.Time) []workerInterval {
	if len(events) == 0 {
		return nil
	}
	ordered := events
	if !slices.IsSortedFunc(events, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) }) {
		ordered = slices.Clone(events)
		slices.SortStableFunc(ordered, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	}

	open := map[[2]string]time.Time{}
	intervals := make([]workerInterval, 0, len(ordered)/2+1)
	emitBounded := func(start, end time.Time) {
		if capEnd := start.Add(workerOpenCap); capEnd.Before(end) {
			end = capEnd
		}
		if end.After(until) {
			end = until
		}
		if start.Before(end) {
			intervals = append(intervals, workerInterval{start: start, end: end})
		}
	}

	for _, e := range ordered {
		if e.SessionID == "" {
			continue
		}
		key := [2]string{e.MachineID, e.SessionID}
		switch e.Kind {
		case "resumed", "continued", "limit_continued", "woke":
			if !e.At.Before(until) {
				continue
			}
			if prev, isOpen := open[key]; isOpen {
				if e.At.Sub(prev) > workerOpenCap {
					emitBounded(prev, prev.Add(workerOpenCap))
					open[key] = e.At
				}
			} else {
				open[key] = e.At
			}
		case "triaged", "failed":
			if prev, isOpen := open[key]; isOpen {
				emitBounded(prev, e.At)
				delete(open, key)
			}
		case "withdrawn":
			if by, _ := e.Detail["by"].(string); by == "gone" {
				if prev, isOpen := open[key]; isOpen {
					emitBounded(prev, e.At)
					delete(open, key)
				}
			}
		}
	}

	for _, start := range open {
		if !start.Before(until) {
			continue
		}
		emitBounded(start, until)
	}
	return intervals
}

// peakConcurrentIntervals delegates sweep-line concurrency calculation to assistant/selfcheck.
func peakConcurrentIntervals(intervals []workerInterval, winStart, winEnd time.Time) int {
	converted := make([]selfcheck.WorkerInterval, len(intervals))
	for i, iv := range intervals {
		converted[i] = selfcheck.NewWorkerInterval(iv.start, iv.end)
	}
	return selfcheck.PeakConcurrentIntervals(converted, winStart, winEnd)
}

// resolveNightWindow resolves the local night-window specification for day/night throughput
// classification from assistant.todos_v2_quiet_hours, falling back to 23:00-08:59 ([23:00, 09:00)) when unset or invalid.
func resolveNightWindow(cfg SettingsFacts) (string, settings.QuietWindow) {
	if qh := cfg.QuietHours(); qh != "" {
		if win, ok := settings.ParseQuietHours(qh); ok {
			return qh, win
		}
	}
	return defaultNightWindow, defaultQuietWindow
}

// buildThroughputUsageBoundsForWindow delegates span boundary generation (aligned to local hours
// and sub-hour night-window boundaries) to assistant/autopull.
func buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until time.Time, loc *time.Location, nightWin settings.QuietWindow) []time.Time {
	start, end := nightWin.Minutes()
	return autopull.BuildThroughputUsageBounds(win7dStart, win24hStart, until, loc, start, end)
}

func spanTotalTokens(sp usagestore.UsageSpan) int64 {
	return max(sp.Input, 0) + max(sp.CacheWrite, 0) + max(sp.CacheRead, 0) + max(sp.Output, 0)
}

func (c *Component) collectEfficiency(
	ctx context.Context,
	win7dStart, win24hStart, until time.Time,
	totalTokens7d int64,
	usageUnknown bool,
) *assistantwire.SelfCheckEfficiency {
	h := c.host
	if ctx.Err() != nil {
		return nil
	}
	if err := c.loadTodos(ctx); err != nil {
		h.Logf("self_check: throughput efficiency load todos: %v", err)
		return &assistantwire.SelfCheckEfficiency{Unknown: true}
	}
	entries := c.todos.EfficiencySamples(win7dStart, until)
	var repoQueryIDs []string
	for _, e := range entries {
		if e.ReadPRs() && e.TodoID() != "" {
			repoQueryIDs = append(repoQueryIDs, e.TodoID())
		}
	}

	if len(repoQueryIDs) > 0 {
		if batchStore, ok := h.Store().(todoRepositoryBatchStore); ok {
			if byTodo, err := batchStore.ListTodoRepositories(ctx, repoQueryIDs); err == nil {
				for i := range entries {
					sample := entries[i].Sample()
					for _, repo := range byTodo[entries[i].TodoID()] {
						for _, link := range repo.Links {
							if link.Role == repositorywire.LinkRoleReference {
								if link.CanonicalURL != "" {
									sample = sample.WithExcludedURLs(link.CanonicalURL)
								}
								continue
							}
							if link.Kind == "pull_request" {
								sample = sample.WithKnownPR(true)
							}
							if link.CanonicalURL != "" {
								sample = sample.WithURLs(link.CanonicalURL)
							}
						}
					}
					entries[i] = NewEfficiencyEntry(entries[i].TodoID(), sample, entries[i].ReadPRs())
				}
			}
		}
	}
	samples := make([]selfcheck.TodoSample, len(entries))
	for i := range entries {
		samples[i] = entries[i].Sample()
	}
	return selfcheck.ComputeEfficiency(samples, win7dStart, win24hStart, until, totalTokens7d, usageUnknown)
}

func (c *Component) instructionBloat(ctx context.Context) *assistantwire.SelfCheckInstructionBloat {
	h := c.host
	if ctx.Err() != nil {
		return nil
	}
	cfg := c.settingsFacts(ctx)
	var assistantNotes string
	if notes := cfg.NotesValue(); notes != nil {
		assistantNotes = strings.TrimSpace(*notes)
	} else if h.HubPresent() {
		assistantNotes = h.AssistantNotes(ctx)
	}
	var (
		ids   []string
		names map[string]string
	)
	if h.HubPresent() {
		ids, names = c.directions.CurrentLeaders(ctx, cfg)
	} else {
		ids, names = c.directions.CurrentLeadersNamed(ctx, cfg, nil, false)
	}
	inactiveSet := map[string]bool{}
	if h.HubPresent() {
		if inactive, err := c.directions.InactiveDirectionLeaders(ctx, ids); err == nil {
			for _, id := range inactive {
				inactiveSet[id] = true
			}
		}
	}
	var eng *kb.Engine
	if h.HubPresent() {
		if e, err := h.KnowledgeEngine(ctx); err == nil {
			eng = e
		}
	}

	directionsUnknown := false
	var dirInputs []selfcheck.DirectionNoteInput
	var rawRepos []selfcheck.RepoTarget
	seenProjects := map[string]bool{}
	addProjectDirs := func(p *kb.Project, fallbackMachine string) {
		if p == nil {
			return
		}
		for _, rawDir := range p.Dirs {
			if m, dirPath, valid := autopull.ParseProjectDir(rawDir); valid {
				rawRepos = append(rawRepos, selfcheck.NewRepoTarget(cmp.Or(m, fallbackMachine), dirPath))
			}
		}
	}

	for _, id := range ids {
		if id == "" || id == cfg.Main() || id == cfg.BackgroundSupervisor() || inactiveSet[id] {
			continue
		}
		d, exists, loaded := c.directions.DirectionSnapshot(ctx, id)
		if !loaded {
			directionsUnknown = true
			continue
		}
		if !exists || d.EndedAt != nil {
			continue
		}
		if d.Notes != "" {
			dirInputs = append(dirInputs, selfcheck.NewDirectionNoteInput(id, cmp.Or(strings.TrimSpace(names[id]), strings.TrimSpace(d.Name)), d.Notes))
		}
		if proj := strings.TrimSpace(d.Project); proj != "" && eng != nil {
			seenProjects[proj] = true
			if p := autopull.ResolveKBProject(eng, proj); p != nil {
				seenProjects[p.Slug] = true
				fallbackMachine := strings.TrimSpace(d.MachineID)
				if fallbackMachine == "" && h.HubPresent() {
					fallbackMachine = c.directions.DirectionMachine(ctx, cfg, id)
				}
				fallbackMachine = cmp.Or(fallbackMachine, cfg.MachineID())
				addProjectDirs(p, fallbackMachine)
			}
		}
	}
	if eng != nil {
		for _, p := range eng.Store.Projects() {
			if p == nil || seenProjects[p.Slug] || !settings.IsActiveProjectStatus(p.Status) {
				continue
			}
			addProjectDirs(p, cfg.MachineID())
		}
	}
	if bs, ok := h.Store().(workspaceBoardStore); ok && bs != nil {
		if st, err := bs.WorkspaceBoard(ctx); err == nil {
			for _, card := range st.Cards {
				if !card.Archived && strings.TrimSpace(card.Cwd) != "" {
					if m, dirPath, valid := autopull.ParseProjectDir(card.Cwd); valid {
						rawRepos = append(rawRepos, selfcheck.NewRepoTarget(cmp.Or(m, c.directions.EffectiveBoardMachine(card.MachineID), cfg.MachineID()), dirPath))
					}
				}
			}
		}
	}

	repos := selfcheck.DedupeRepoTargets(rawRepos, c.fleet.CanonicalMachine, selfcheck.BloatMaxRepos)
	knownReachable := map[string]bool{}
	hasDeviceRoster := false
	if devs, present := c.fleet.FleetSummaries(); present {
		if len(devs) > 0 {
			hasDeviceRoster = true
			for _, d := range devs {
				if d.ID != "" {
					knownReachable[c.fleet.CanonicalMachine(d.ID)] = d.Reachable
				}
			}
		}
	}

	probe := func(pctx context.Context, machine, repoRoot string) ([]selfcheck.RepoFileMeasure, int) {
		if machine == "" {
			return nil, 1
		}
		if hasDeviceRoster {
			if reachable, known := knownReachable[c.fleet.CanonicalMachine(machine)]; known && !reachable {
				return nil, 1
			}
		}
		callNode := func(method string, params, out any) error {
			if c.fleet.HasNode(machine) {
				return h.NodeCall(pctx, machine, method, params, out)
			}
			if !h.HubPresent() {
				return assistantwire.ErrNoDevice
			}
			return h.Call(pctx, machine, method, params, out)
		}
		paths := make([]string, len(selfcheck.InstructionFileNames))
		for i, name := range selfcheck.InstructionFileNames {
			paths[i] = selfcheck.JoinRepoPath(repoRoot, name)
		}
		var statRes struct {
			Stats []struct {
				Path string `json:"path"`
				Kind string `json:"kind"`
				Size int64  `json:"size"`
			} `json:"stats"`
		}
		if err := callNode(methodFsStat, map[string]any{"paths": paths}, &statRes); err != nil {
			return nil, 1
		}
		byPath := make(map[string]struct {
			kind string
			size int64
		}, len(statRes.Stats))
		for _, st := range statRes.Stats {
			byPath[st.Path] = struct {
				kind string
				size int64
			}{kind: st.Kind, size: st.Size}
		}
		var measures []selfcheck.RepoFileMeasure
		skipped := 0
		for i, name := range selfcheck.InstructionFileNames {
			st, ok := byPath[paths[i]]
			if !ok {
				skipped++
				continue
			}
			switch st.kind {
			case "missing":
				continue
			case "denied":
				skipped++
			case "file":
				if st.size <= 0 {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, 0, 0))
					continue
				}
				if st.size > selfcheck.BloatMaxReadBytes || pctx.Err() != nil {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, st.size, 0))
					continue
				}
				var fc struct {
					Size      int64  `json:"size"`
					Text      string `json:"text"`
					Truncated bool   `json:"truncated"`
				}
				if err := callNode(methodFileRead, map[string]any{"path": paths[i], "offset": 0, "stream": false}, &fc); err != nil {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, st.size, 0))
					continue
				}
				size := st.size
				if size <= 0 {
					size = max(fc.Size, int64(len(fc.Text)))
				}
				lines := 0
				if !fc.Truncated {
					_, lines = selfcheck.MeasureText(fc.Text)
				}
				measures = append(measures, selfcheck.NewRepoFileMeasure(name, size, lines))
			}
		}
		return measures, skipped
	}

	out := selfcheck.AuditInstructionBloat(ctx, assistantNotes, dirInputs, repos, directionsUnknown, probe)
	if h.HubPresent() {
		var extPlugins struct {
			Instructions      string                                    `json:"instructions"`
			InstructionBlocks []assistantwire.ExtensionInstructionBlock `json:"instruction_blocks"`
		}
		if err := h.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsAssistant, struct {
			Machine string `json:"machine_id"`
		}{Machine: cfg.MachineID()}, &extPlugins); err == nil {
			selfcheck.AppendExtensionInstructionsBloat(out, instprep.EffectiveExtensionInstructionsText(cfg.InstructionMode(), extPlugins.Instructions, extPlugins.InstructionBlocks))
		}
	}
	return out
}
