// Package autostart owns the Inbox AI twin's timing: debounce, delayed auto-start and delivery-backoff alarms, the
// due-auto-start sweep and the ready/failed notifications. The ledger keeps the candidates and their state; the root
// only starts the confirmed Agent and supplies configuration, location and the hub notification port.
//
//persona:layer application
package autostart

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is what the timing and sweep ask of the assistant around it.
type Host interface {
	RunCtx() context.Context
	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	Config(ctx context.Context) assistantwire.InboxConfig
	Location(ctx context.Context) *time.Location
	HandInbox(ctx context.Context)
	Stopping() bool
	// StartConfirmed launches one due suggestion through the existing confirmation path.
	StartConfirmed(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited, auto bool,
		startNew, readonly *bool) (record.InboxItem, error)
	Notify(ctx context.Context, n assistantwire.Notification)
}

// Timing holds the three coalesced alarms. They are state of the flow, not of individual items.
type Timing struct {
	book        *ledger.Book
	activeChats *inboxautoagent.ActiveChatTracker
	host        Host

	debounceWake  inboxautoagent.WakeAlarm
	autoStartWake inboxautoagent.WakeAlarm
	deliveryWake  inboxautoagent.WakeAlarm
}

// New binds the alarms and sweep to the ledger, the shared active-chat tracker and the Agent-start port.
func New(book *ledger.Book, activeChats *inboxautoagent.ActiveChatTracker, host Host) *Timing {
	return &Timing{book: book, activeChats: activeChats, host: host}
}

// StopAll stops every alarm when the AI twin is switched off.
func (t *Timing) StopAll() {
	t.debounceWake.Stop()
	t.autoStartWake.Stop()
	t.deliveryWake.Stop()
}

// StopDelivery stops the delivery-backoff alarm when delivery or task waiting ends it.
func (t *Timing) StopDelivery() { t.deliveryWake.Stop() }

// Reconcile recomputes persisted auto-start deadlines after a configuration change and rearms the start alarm.
func (t *Timing) Reconcile(ctx context.Context) {
	if !t.book.Loaded() {
		return
	}
	cfg, err := t.host.FreshConfig(ctx)
	if err != nil {
		cfg = t.host.Config(ctx)
	}
	loc, now := t.host.Location(ctx), time.Now()
	t.book.ReconcileAutoStarts(ctx, cfg.Agent, now, loc)
	t.SyncAutoStartWake(cfg.Agent, now)
}

// ClearDebounces ends quiet periods for the changed configuration, optionally only for the named source moves.
func (t *Timing) ClearDebounces(ctx context.Context, cfg assistantwire.InboxAgentConfig, now time.Time, only ...source.Move) {
	if !inboxautoagent.HasAnyChatDebounce(cfg) {
		t.debounceWake.Stop()
	}
	var among func(id, last string) bool
	if len(only) > 0 {
		among = func(id, last string) bool { return slices.Contains(only, source.NewMove(id, last)) }
	}
	t.book.EndQuiet(ctx, now, cfg, t.activeChats, among)
}

// SyncDebounceWake rearms the single debounce alarm for the earliest quiet deadline.
func (t *Timing) SyncDebounceWake(cfg assistantwire.InboxAgentConfig, now time.Time) {
	if !t.book.Loaded() || !(cfg.Enabled && inboxautoagent.HasAnyChatDebounce(cfg)) {
		t.debounceWake.Stop()
		return
	}
	inboxautoagent.SyncFutureDebounceWake(&t.debounceWake, t.book.QuietEnds(), now,
		func() { t.host.HandInbox(t.host.RunCtx()) })
}

// SyncAutoStartWake rearms the single delayed-start alarm for the earliest due suggestion.
func (t *Timing) SyncAutoStartWake(cfg assistantwire.InboxAgentConfig, now time.Time) {
	if !t.book.Loaded() || !cfg.Enabled {
		t.autoStartWake.Stop()
		return
	}
	inboxautoagent.SyncFutureDebounceWake(&t.autoStartWake, t.book.AutoStarts(), now,
		func() { t.Check(t.host.RunCtx(), time.Now(), false) })
}

// SyncDeliveryWake rearms the delivery-backoff alarm unless the manager is stopping.
func (t *Timing) SyncDeliveryWake(cfg assistantwire.InboxAgentConfig, now time.Time) {
	if !t.book.Loaded() || !(cfg.Enabled && !t.host.Stopping()) {
		t.deliveryWake.Stop()
		return
	}
	inboxautoagent.SyncFutureDebounceWake(&t.deliveryWake, t.book.DeliveryEnds(), now, func() {
		if !t.host.Stopping() {
			t.host.HandInbox(t.host.RunCtx())
		}
	})
}

// Check starts the suggestions whose delay and concurrency window are due, and collects debounce deadlines.
func (t *Timing) Check(ctx context.Context, now time.Time, wakeDebounced ...bool) {
	if !t.book.Loaded() {
		return
	}
	cands, debounceDeadlines, running := t.book.AutoStartsPlanned()
	if (len(wakeDebounced) == 0 || wakeDebounced[0]) && len(debounceDeadlines) > 0 {
		inboxautoagent.CollectDebounceWake(&t.debounceWake, debounceDeadlines, now,
			func() { t.host.HandInbox(t.host.RunCtx()) })
	}
	if len(cands) == 0 {
		t.autoStartWake.Stop()
		return
	}
	loc := t.host.Location(ctx)
	inboxautoagent.RunDueAutoStartSweep(cands,
		ledger.AutoStart.At, ledger.AutoStart.ID, now, running,
		func() (assistantwire.InboxConfig, bool) { c, err := t.host.FreshConfig(ctx); return c, err == nil },
		func(c assistantwire.InboxConfig) bool { return c.Agent.Enabled },
		func(c assistantwire.InboxConfig) int { return inboxautoagent.AutoAgentConcurrency(c.Agent) },
		func() { t.Reconcile(ctx) },
		func(c assistantwire.InboxConfig) { t.SyncAutoStartWake(c.Agent, time.Now()) },
		func(cand ledger.AutoStart, stepCfg assistantwire.InboxConfig) {
			it, g, ok := t.book.BeginAutoStart(ctx, cand, stepCfg.Agent,
				ledger.NewReplyRules(stepCfg.ReplyPolicy, stepCfg.Visibility), now, loc)
			if !ok {
				return
			}
			_, _ = t.host.StartConfirmed(ctx, it, &g, g.Text, false, true, nil, nil)
			t.book.EndAutoStart(cand.ID())
		})
}

// NotifyReady records that the ready notification was told and sends it through the hub.
func (t *Timing) NotifyReady(ctx context.Context, id string, version, triggerSeq int) {
	if r, ok := t.book.AgentReady(id, version, triggerSeq); ok {
		t.Notify(ctx, r.Notice())
		r.Told(ctx)
	}
}

// Notify sends one auto-agent notification; an absent hub or a failed send is only logged.
func (t *Timing) Notify(ctx context.Context, n assistantwire.Notification) {
	t.host.Notify(ctx, n)
}
