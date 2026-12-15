package inboxrun

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// CollectedItem is one thing after the root applied it to the Inbox.
type CollectedItem struct {
	ID      string
	Title   string
	Preview string
	Body    string
	Tags    []Tag
	// New is true when this run created the item or moved it to a new record,
	// so the script action runs at most once per distinct record.
	New bool
}

// Host is what the component needs from the root assistant package. The root
// implements it with thin adapters over the inbox book and settings store.
type Host interface {
	// Store returns the durable settings KV (the manager store).
	Store() KV
	// LastSourceRuns returns the latest source_run time per source id, used for
	// interval throttling so the component needs no Service field.
	LastSourceRuns(ctx context.Context) map[string]time.Time
	// CollectThings applies one source's things through the normal Inbox
	// collection path (dedup, persistence, deterministic rule tier) and reports
	// the resulting items.
	CollectThings(ctx context.Context, sourceID, name string, things []connectorwire.InboxThing) ([]CollectedItem, error)
	// ApplyVerdict files (done), FYIs (fyi) or elevates (escalate) one item. A
	// script failure also calls this with escalate.
	ApplyVerdict(ctx context.Context, itemID, action, note string) error
	// Logf records a diagnostic line.
	Logf(format string, args ...any)
}

// Runner runs command sources and script rules. It is stateless: interval
// throttling comes from the persisted audit ring, so a Service constructs a
// fresh Runner per tick without owning a field.
type Runner struct {
	host Host
	now  func() time.Time
}

// NewRunner builds a Runner.
func NewRunner(host Host) *Runner {
	return &Runner{host: host, now: time.Now}
}

// RunDue scans the config once and runs every enabled source whose interval is
// due. It returns the number of source runs attempted.
func (r *Runner) RunDue(ctx context.Context, cfg Config) int {
	cfg.Normalize()
	if !cfg.Enabled {
		return 0
	}
	now := r.now().UTC()
	lastRuns := r.host.LastSourceRuns(ctx)
	ran := 0
	for _, src := range cfg.Sources {
		if !src.Enabled {
			continue
		}
		if !NextDue(lastRuns[src.ID], time.Duration(src.IntervalSeconds)*time.Second, now) {
			continue
		}
		ran++
		r.RunSource(ctx, cfg, src)
	}
	return ran
}

// RunSource executes one source, parses and ingests its records, then runs the
// matching script rules for the new items.
func (r *Runner) RunSource(ctx context.Context, cfg Config, src CommandSource) {
	started := r.now().UTC()
	timeout := time.Duration(src.TimeoutSeconds) * time.Second
	res := RunExecutable(ctx, src.Command, src.Args, nil, timeout)
	detail := res.Stderr
	ok := res.ExitCode == 0 && !res.TimedOut
	if res.TimedOut {
		detail = "command timed out after " + timeout.String()
	}
	if res.ExitCode != 0 && !res.TimedOut {
		detail = clip(detail, 512)
	}
	_ = AppendAudit(ctx, r.host.Store(), AuditEntry{
		Kind: "source_run", RefID: src.ID, RefName: src.Name, OK: ok,
		ExitCode: res.ExitCode, TimedOut: res.TimedOut, Truncated: res.Truncated,
		DurationMS: res.Duration.Milliseconds(), Detail: detail,
	})
	if !ok {
		r.host.Logf("inboxrun: source %q failed: %s", src.ID, detail)
		return
	}
	records, err := ParseOutput(src.Format, res.Stdout)
	if err != nil {
		_ = AppendAudit(ctx, r.host.Store(), AuditEntry{
			Kind: "source_run", RefID: src.ID, RefName: src.Name, OK: false,
			DurationMS: res.Duration.Milliseconds(), Detail: clip("parse: "+err.Error(), 512),
		})
		r.host.Logf("inboxrun: source %q output parse failed: %v", src.ID, err)
		return
	}
	if len(records) == 0 {
		return
	}
	things := ToThings(src, records, started)
	items, err := r.host.CollectThings(ctx, SourceID, src.Name, things)
	if err != nil {
		_ = AppendAudit(ctx, r.host.Store(), AuditEntry{
			Kind: "source_run", RefID: src.ID, RefName: src.Name, OK: false,
			DurationMS: res.Duration.Milliseconds(), Detail: clip("ingest: "+err.Error(), 512),
		})
		r.host.Logf("inboxrun: source %q ingest failed: %v", src.ID, err)
		return
	}
	r.applyRules(ctx, cfg, src.ID, items)
}

// applyRules finds a matching rule for each new item and runs its script.
func (r *Runner) applyRules(ctx context.Context, cfg Config, sourceID string, items []CollectedItem) {
	scripts := map[string]Script{}
	for _, sc := range cfg.Scripts {
		scripts[sc.ID] = sc
	}
	for _, it := range items {
		if !it.New {
			continue
		}
		rule := MatchRule(cfg.Rules, sourceID, it.Tags)
		if rule == nil {
			continue
		}
		sc, ok := scripts[rule.ScriptID]
		if !ok || !sc.Enabled {
			continue
		}
		r.runScriptFor(ctx, rule, sc, it)
	}
}

// MatchRule returns the first enabled-shaped rule matching the source and one of
// the item's tags. Rules are evaluated in registration order; the caller keeps
// the list deterministic.
func MatchRule(rules []Rule, sourceID string, tags []Tag) *Rule {
	for i := range rules {
		rl := &rules[i]
		if rl.Source != sourceID {
			continue
		}
		for _, t := range tags {
			if t.Key == rl.Tag && t.Value == rl.Value {
				return rl
			}
		}
	}
	return nil
}

func (r *Runner) runScriptFor(ctx context.Context, rule *Rule, sc Script, it CollectedItem) {
	payload := ItemPayload{
		ID: it.ID, Source: SourceID, Kind: "command", Title: it.Title,
		Preview: it.Preview, Body: it.Body, Tags: it.Tags,
	}
	raw, _ := json.Marshal(payload)
	timeout := time.Duration(sc.TimeoutSeconds) * time.Second
	res := RunExecutable(ctx, sc.Path, sc.Args, raw, timeout)
	verdict := Verdict{Action: VerdictEscalate}
	ok := res.ExitCode == 0 && !res.TimedOut
	note := ""
	if ok {
		v, err := ParseVerdict(res.Stdout)
		if err != nil {
			ok = false
			note = "invalid script verdict: " + err.Error()
		} else {
			verdict = v
			note = v.Note
		}
	} else if res.TimedOut {
		note = "script timed out"
	} else {
		note = clip(firstNonEmpty(res.Stderr, "script exited "+itoa(res.ExitCode)), 512)
	}
	if !ok {
		// Fail closed: the item stays on the normal user/AI path.
		verdict.Action = VerdictEscalate
	}
	applyErr := r.host.ApplyVerdict(ctx, it.ID, verdict.Action, note)
	detail := note
	if applyErr != nil {
		detail = clip(fmt.Sprintf("%s; apply: %v", detail, applyErr), 512)
		r.host.Logf("inboxrun: apply verdict for %s failed: %v", it.ID, applyErr)
	}
	_ = AppendAudit(ctx, r.host.Store(), AuditEntry{
		Kind: "script_run", RefID: sc.ID, RefName: sc.Name, ItemID: it.ID, RuleID: rule.ID,
		OK: ok && applyErr == nil, ExitCode: res.ExitCode, Verdict: verdict.Action,
		TimedOut: res.TimedOut, Truncated: res.Truncated, DurationMS: res.Duration.Milliseconds(),
		Detail: clip(detail, 512),
	})
}

// Loop ticks until ctx ends. The interval is short so a newly enabled source is
// picked up promptly; due timing still comes from each source's own interval.
const LoopTick = 15 * time.Second

// Loop runs RunDue on a ticker. Config is read through the host each tick so
// setting changes take effect without a restart.
func (r *Runner) Loop(ctx context.Context, load func(context.Context) (Config, error)) {
	t := time.NewTicker(LoopTick)
	defer t.Stop()
	r.tick(ctx, load)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.tick(ctx, load)
		}
	}
}

func (r *Runner) tick(ctx context.Context, load func(context.Context) (Config, error)) {
	cfg, err := load(ctx)
	if err != nil {
		r.host.Logf("inboxrun: config load failed: %v", err)
		return
	}
	r.RunDue(ctx, cfg)
}
