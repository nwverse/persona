package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// DefaultSettingCardWait is how long a schedule approval card waits for the owner before expiring (matching
// settings_tool.go's settingCardWait).
const DefaultSettingCardWait = 15 * time.Minute

// titleTask is the fixed-title kind for a scheduled task's conversation (matching titles.go's titleTask).
const titleTask = "定时" // i18n-ignore: stored fixed title kind, matches titles.go titleTask

// What the schedule uses of the root package's small helpers, here so it does not reach back for them. Each is a copy
// of the root's (named after it), which keeps its own: the request's body, the settings' compare-and-swap, what a
// turn's items say, and a few of the turn and time rules.

// randomHex is n random bytes in hex. The root's service.go.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// newSessionUUID generates a UUID-shaped random conversation id, matching the root's newGuestSessionID (guest.go).
func newSessionUUID() string {
	id := randomHex(16)
	return fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:])
}

// sameTurn reports whether c is still at the turn that began at turnAt (matching agentdelivery.SameTurn).
func sameTurn(c proto.Session, turnAt time.Time) bool {
	d := c.UpdatedAt.Sub(turnAt)
	return d > -2*time.Second && d < 2*time.Second
}

// NextFanoutSlot is keptwatch.NextSlot over sender's deferred wakes among waits; deadline waits carry NotBefore.
func NextFanoutSlot(actual map[string]time.Time, waits []DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time {
	var queued []keptwatch.Queued
	for _, w := range waits {
		if w.Kind == DelayedFanoutWake && w.Fanout != nil && w.Fanout.Sender == sender {
			queued = append(queued, keptwatch.NewDeadlineQueued(w.ID, w.Fanout.Target, w.At, w.Fanout.NotBefore, w.Claim != ""))
		}
	}
	return keptwatch.NextSlot(actual, queued, excludeID, beforeAt, now)
}

// fetchLastTurnItems reads the latest turn of (machine, sid) over platform.Base, matching Service.lastTurnItems.
func fetchLastTurnItems(ctx context.Context, base platform.Base, machine, sid string) ([]proto.Item, bool) {
	_, items, err := turnread.FetchLastTurns(ctx, base, machine, sid, 1)
	return items, err == nil
}

func (c *Component) lastTurnItems(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	if c.lastTurnFn != nil {
		return c.lastTurnFn(ctx, machine, sid)
	}
	return fetchLastTurnItems(ctx, c.host, machine, sid)
}

func (c *Component) taskOwnOrigin(ctx context.Context, t Task) bool {
	if c.taskOriginFn != nil {
		return c.taskOriginFn(ctx, t)
	}
	if c.originsOf == nil {
		return false
	}
	o, _ := c.originsOf().Of(ctx, t.RunSessionID)
	return o.Is(originTaskKind) && (o.Ref() == "" || o.Ref() == t.ID) && o.Names(t.RunMachineID)
}

func (c *Component) userOpened(ctx context.Context, id string) bool {
	if c.userOpenedFn != nil {
		return c.userOpenedFn(ctx, id)
	}
	if c.originsOf == nil {
		return false
	}
	o, _ := c.originsOf().Of(ctx, id)
	return o.Is("user") && o.ByStart() && o.Extension() == ""
}

func (c *Component) titleFixed(machine, id string, started time.Time, topic string) {
	if c.titles != nil && c.titles.Fixed(machine, id, started, titleTask, topic, c.host.Location(context.Background()), false) {
		c.host.Publish(context.Background())
	}
}

func (c *Component) clearOriginDevice(sid string) {
	if c.originDevices != nil {
		c.originDevices.Set(sid, "")
	}
}

func (c *Component) noteAsked(session string) {
	if c.doneAlerts != nil {
		c.doneAlerts.NoteAsked(session, time.Now())
	}
}

func (c *Component) noteReportTurn(session string) {
	if c.doneAlerts != nil {
		c.doneAlerts.NoteReportTurn(session, time.Now())
	}
}

// withTaskViewMemo shares the hub's inventory, settings, and launcher views across task rows (#22219).
func withTaskViewMemo(ctx context.Context) context.Context {
	return models.WithLauncherViewMemo(models.WithRequestDeviceMemo(devicelist.WithCachedDevices(ctx)))
}

func (c *Component) sendUnknown(err error) bool {
	if c.sendUnknownFn != nil {
		return c.sendUnknownFn(err)
	}
	return callerror.SendUnknown(err)
}

func (c *Component) relayLedger() *relay.Ledger {
	if c.relaysOf == nil {
		return nil
	}
	return c.relaysOf()
}

func (c *Component) ensureFanoutLoaded(ctx context.Context) {
	if r := c.relayLedger(); r != nil {
		r.EnsureLoaded(ctx)
	}
}

func (c *Component) handedOver(id string) bool {
	if c.handedOverFn != nil {
		return c.handedOverFn(id)
	}
	r := c.relayLedger()
	return r != nil && r.HandedOver(id)
}

func (c *Component) scheduledWake(id string, now time.Time) {
	if r := c.relayLedger(); r != nil {
		r.ScheduledWake(id, now)
	}
}

// RunHold reports how long a due run of t into a conversation the owner is currently talking in should wait.
func RunHold(limits relay.Timing, present map[string]time.Time, t Task, due, now time.Time) time.Duration {
	id := t.RunSessionID
	if t.ContinuesSource() {
		id = t.SessionID
	}
	if id == "" {
		return 0
	}
	spoke, ok := present[id]
	return supervisequeue.RunHold(spoke, ok, due, now, limits.Present, limits.Decision)
}

func (c *Component) ownerHold(now time.Time) func(Task, time.Time) time.Duration {
	r := c.relayLedger()
	if r == nil {
		return func(Task, time.Time) time.Duration { return 0 }
	}
	present := r.Presence(now)
	limits := r.Timings()
	return func(task Task, due time.Time) time.Duration { return RunHold(limits, present, task, due, now) }
}

func (c *Component) keepNoticeLater(to, src, title, text string) (int, bool) {
	if c.keepNoticeFn != nil {
		return c.keepNoticeFn(to, src, title, text)
	}
	r := c.relayLedger()
	if r == nil {
		return 0, false
	}
	n, _, _, err := r.KeepQuiet(to, relay.Message{
		From:      src,
		FromTitle: title,
		Tool:      src,
		Text:      text,
		At:        time.Now().UTC(),
	}, time.Now(), c.host.Lang(context.Background()))
	return n, err == nil
}

func (c *Component) humanSentHas(session, id, text string, picture bool, line string) bool {
	if c.humanSentHasFn != nil {
		return c.humanSentHasFn(session, id, text, picture, line)
	}
	return c.humanSent != nil && c.humanSent.Has(session, id, text, picture, line)
}

func (c *Component) humanSentFirst(session, text, line string) bool {
	if c.humanSentFirstFn != nil {
		return c.humanSentFirstFn(session, text, line)
	}
	return c.humanSent != nil && c.humanSent.HasFirst(session, text, line)
}

func (c *Component) isGuest(ctx context.Context, machine, session string) bool {
	if c.isGuestFn != nil {
		return c.isGuestFn(ctx, machine, session)
	}
	if c.guests == nil {
		return false
	}
	_, guest, err := c.guests.GuestOf(ctx, machine, session)
	if err != nil {
		c.host.Logf("assistant: %v", err)
	}
	return guest
}

func (c *Component) storeInstalled() bool {
	if c.storeFn != nil {
		return c.storeFn.Load() != nil
	}
	return c.host.Store() != nil
}

const (
	scheduleWriterLeaseTTL            = 15 * time.Second
	scheduleWriterLeaseReclaimTimeout = 250 * time.Millisecond
)

func (c *Component) observeStoreWriteErr(err error) {
	if store, ok := c.host.Store().(writerlease.Store); ok {
		c.writerLease.ObserveWriteErr(c.host.RunCtx(), store, err, scheduleWriterLeaseTTL, scheduleWriterLeaseReclaimTimeout, c.host.Logf)
	}
}

func (c *Component) skillCatalogFor(ctx context.Context, machine, sid string, params map[string]any) (assistantskills.Catalog, error) {
	if c.inventory == nil {
		return assistantskills.Catalog{}, errors.New("assistant execution environment is unavailable")
	}
	return c.inventory().SkillCatalog(ctx, machine, sid, params)
}

func (c *Component) validateTaskSelections(ctx context.Context, machine, sid string, params map[string]any, promptSelections bool) error {
	if c.validateTaskSelectionsFn != nil {
		return c.validateTaskSelectionsFn(ctx, machine, sid, params, promptSelections)
	}
	if c.inventory == nil {
		return nil
	}
	return c.inventory().ValidateTaskSelections(ctx, machine, sid, params, promptSelections)
}

// writeBodyErr answers a body decodeBody could not use: 413 (proto.CodeTooLarge) when err is over the limit, else 400
// with bad (the caller's own message, or err itself). The root's body.go.
func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

func marshalCanonicalJSON(v any) []byte { return scheduledrun.MarshalCanonicalJSON(v) }
func settingJSONEqual(a, b any) bool    { return scheduledrun.SettingJSONEqual(a, b) }
func cloneViaJSON[T any](v T) T         { return scheduledrun.CloneViaJSON(v) }
func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	return scheduledrun.MergeMapDelta(base, target, fresh)
}

// settingRevisionCAS is the row-revision compare-and-set interface exposed by *db.DB and repositorystore.Store.
// The root's writer_lease.go.
type settingRevisionCAS interface {
	SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error)
	CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error)
}

func splitLastTurn(items []proto.Item) (earlier, last []proto.Item) {
	return scheduledrun.SplitLastTurn(items)
}

func turnExchange(items []proto.Item) (ask, answer string) {
	return scheduledrun.TurnExchange(items)
}

func taskReplyItem(items []proto.Item) proto.Item {
	return scheduledrun.TaskReplyItem(items)
}

func turnReplyText(text string, clipped bool) string {
	return scheduledrun.TurnReplyText(text, clipped)
}

// userStoppedNotice is the notice the transcript reader puts where the user stopped a turn (Claude Code's "[Request
// interrupted by user]", Codex's turn_aborted; transcript/user_text.go, codex.go). The root's done.go.
const userStoppedNotice = transcript.InterruptedNotice

// silentTurn: a turn the node could read (it has items, at least the prompt) in which the agent neither replied nor
// called a tool. Claude Code ends a turn so, without an error, when the model service answers 200 with nothing in it
// (it retries once with a hidden "no visible output" prompt, then stops); Codex's rollout maps to the same items.
// Thinking alone is no output: the user sees nothing. The root's done.go.
func silentTurn(items []proto.Item) bool {
	none, stopped := turnWithoutOutput(items)
	return none && !stopped // stopped: the user stopped it (Esc), no failure to report
}

func turnWithoutOutput(items []proto.Item) (none, stopped bool) {
	return scheduledrun.TurnWithoutOutput(items)
}

// sameOptionalTime: a and b are both unset, or the same time. The root's receipt_rechecks.go.
func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// nodeOutdated: the hub refused a call for something the node is too old for. The root's start_profile.go.
func nodeOutdated(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeNodeOutdated
}

// LastRunes is the end of s, at most n characters, starting with … where it was cut.
func LastRunes(s string, n int) string { return textfmt.LastRunes(s, n) }

// The root's own words and numbers the schedule names, here so they are not interface methods: a constant is no
// collaborator (#24453). Each is a copy of the root's, which keeps its own, and its comment names the file it has to
// agree with.

// silentTurnErrorIn is the interrupted receipt's detail for a turn with no output at all, in l. The root's
// tasks_follow.go.
func silentTurnErrorIn(l i18n.Lang) string { return i18n.T(l, "assistant-tasks.silent_turn") }

// skillReferenceError is the refusal a task carrying a skill reference it may not gets. The root's skill_mentions.go.
func skillReferenceError() error {
	return &rpc.Error{Code: "skill_unavailable", Message: assistantskills.ErrReference.Error(),
		Data: []byte(`{"delivered":"none","retryable":false}`)}
}

// maxSettingCASAttempts is how many times a settings compare-and-swap is replayed. As conversation/relay's casAttempts.
const maxSettingCASAttempts = 16

// meetingProfile is the profile a meeting's conversation starts with. The root's start_profile.go.
const meetingProfile = "legacy"

// The card sources a scheduled run's notices carry (docs/assistant/assistant.md "Scheduled tasks"). The root's
// card_layers.go, which lists them with every other source.
const (
	cardBriefFallback      = "brief_fallback"       // the briefing itself, when its run failed
	cardScheduleFailed     = "schedule_failed"      // a scheduled run failed
	cardScheduleLimitRetry = "schedule_limit_retry" // a run waiting out a usage limit
	cardScheduleRecovered  = "schedule_recovered"   // a task that completed after an alerted failure
	cardScheduleSkipped    = "schedule_skipped"     // a skipped scheduled run
	cardScheduleStreak     = "schedule_streak"      // scheduled runs failing in a row
)
