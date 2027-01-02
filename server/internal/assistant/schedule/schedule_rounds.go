package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A scheduled task's own rounds start work by trusted source (#51797). The task is one the owner subscribed to
// (OwnerSubscribed), its run conversation is the task's own, the owner fingerprint matches and the whole conversation
// is free of external content (conversationClean). Such a round may start its writable tasks without an owner card.
// A round that read outside content, runs into a source conversation or carries injected facts/report/state still
// waits on the owner's Start.

// ConfigBasis names what a schedule's configuration identity is: prompt, where its runs go, space and what the hub
// adds to the prompt. Notice grants bind to it.
func (t Task) ConfigBasis(binding ...assistantwire.ModelBinding) string {
	parts := []string{strings.TrimSpace(t.Prompt), t.MachineID, t.SessionID, t.Space,
		strconv.FormatBool(t.Facts), strconv.FormatBool(t.Report)}
	if t.EveryRunNotice || t.Push != PushEvery {
		parts = append(parts, "push", t.Push, strconv.FormatBool(t.EveryRunNotice))
	}
	if t.PromptSelections {
		parts = append(parts, "prompt_selections")
	}
	if t.ExecutionMachineID != "" || t.Cwd != "" {
		parts = append(parts, t.ExecutionMachineID, t.Cwd)
	}
	if t.Tier != "" {
		parts = append(parts, "tier", t.Tier)
	}
	if len(binding) > 0 {
		raw, _ := json.Marshal(binding[0])
		parts = append(parts, "model", string(raw))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// ScheduledBriefingAllowed: the task's own first-turn notify_user is a scheduled briefing delivery, and the hub may
// let it through push grading. An owner-approved every-run notice stays valid only while the task is what the owner
// approved, and a built-in morning / evening routine with facts is allowed in its default shape. Non-owner/visitor
// tasks never qualify even if a prior owner NoticeGrant still matches NoticeBasis.
func (t Task) ScheduledBriefingAllowed() bool {
	if t.PushesOnlyAsked() || t.PageID != "" || t.Visitor || t.DMVisitor != "" || !(t.EveryRunNotice || t.Facts) {
		return false
	}
	if t.NoticeGrant != "" && t.NoticeGrant == t.NoticeBasis() {
		return true
	}
	if t.ID == "morning" || t.ID == "evening" {
		for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
			for _, builtIn := range TasksFrom(DefaultRoutines(lang), nil) {
				if t.ID == builtIn.ID && t.NoticeBasis() == builtIn.NoticeBasis() {
					return true
				}
			}
		}
	}
	return false
}

// NoticeBasis names the task configuration a scheduled-briefing notice grant is given under.
func (t Task) NoticeBasis() string {
	config, _ := json.Marshal([]any{t.ID, t.Title, t.ConfigBasis(), t.Repeat, t.Time, t.Weekdays,
		t.Cron, t.EveryMinutes, t.Inbox, t.TodoID, t.Delivery})
	digest := sha256.Sum256(config)
	return hex.EncodeToString(digest[:])
}

// ownerRoundEligible reports whether the hub adds no outside content to t's prompt and the round runs in a
// conversation of its own outside a space.
func (t Task) ownerRoundEligible() bool {
	return !t.PromptSelections && !t.Facts && !t.Report && t.SessionID == "" && t.Space == "" &&
		(t.StateNote == nil || strings.TrimSpace(t.StateNote.Text) == "")
}

// ---- the rounds the hub started ----

// schedRound is a round the hub sent for scheduled task task into a conversation: what task_plan from that
// conversation checks its turn against (scheduledRoundOf). In memory only: after a hub restart a round's plan asks.
type schedRound struct {
	Task     string `json:"-"`
	runID    string
	at       time.Time
	basis    string
	label    string
	briefing bool
	proof    runProof // of the conversation this round started (schedule_run_proof.go)
	ownStart bool     // the round starts a conversation of the task's own, until AdoptConversation saves it
}

func (r schedRound) matchesRun(run ScheduleRun) bool {
	if r.Task != run.RefID {
		return false
	}
	if r.runID != "" {
		return r.runID == run.ID
	}
	return r.at.Equal(run.At)
}

// RoundTTL bounds how long after it was sent a round's turn may still hand out work under its schedule's provenance.
const RoundTTL = 2 * time.Hour

func RoundKey(machine, session string) string { return machine + "\x00" + session }

// NoteRound records that the hub is sending a round of task into session on machine.
func (c *Component) NoteRound(machine, session, task, basis string, at time.Time, snapshot ...Task) {
	c.noteRunRound(machine, session, task, basis, "", at, snapshot...)
}

func (c *Component) noteRunRound(machine, session, task, basis, runID string, at time.Time, snapshot ...Task) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	c.sched.noteRoundLocked(machine, session, schedRound{Task: task, runID: runID, at: at, basis: basis}, snapshot...)
}

// noteStartRound is noteRunRound for the conversation a run of task starts, with what the start proves of it. A task
// that lost the owner's trust since the start was planned gets the snapshot, so nothing is proven.
func (c *Component) noteStartRound(machine, session string, task Task, at time.Time, snapshot Task, proof runProof) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if i := c.sched.IndexLocked(task.ID); proof == runClean && (i < 0 || !c.sched.Tasks[i].ownerTrusted()) {
		proof = runUnproven
	}
	c.sched.noteRoundLocked(machine, session, schedRound{Task: task.ID, runID: task.promptRunID, at: at, proof: proof, ownStart: true}, snapshot)
}

// startingOwnLocked reports whether a task is starting session as its own conversation right now and has not saved it yet.
// Like RunSessionID it goes by the session alone.
func (sc *Schedule) startingOwnLocked(session string, now time.Time) bool {
	for k, rounds := range sc.rounds {
		if strings.HasSuffix(k, "\x00"+session) && slices.ContainsFunc(rounds, func(r schedRound) bool { return r.ownStart && now.Sub(r.at) <= RoundTTL }) {
			return true
		}
	}
	return false
}

// startedOwnLocked ends what startingOwnLocked reports: from here on the task's RunSessionID says whose session is.
func (sc *Schedule) startedOwnLocked(machine, session, task string) {
	for i, r := range sc.rounds[RoundKey(machine, session)] {
		if r.Task == task {
			sc.rounds[RoundKey(machine, session)][i].ownStart = false
		}
	}
}

func (sc *Schedule) noteRoundLocked(machine, session string, round schedRound, snapshot ...Task) {
	if machine == "" || session == "" {
		return
	}
	if sc.rounds == nil {
		sc.rounds = map[string][]schedRound{}
	}
	k := RoundKey(machine, session)
	// The latest occurrence owns the live round even while the previous watcher is still settling.
	list := slices.DeleteFunc(sc.rounds[k], func(r schedRound) bool { return r.Task == round.Task || round.at.Sub(r.at) > RoundTTL })
	if len(snapshot) == 1 && snapshot[0].ID == round.Task {
		round.label = snapshot[0].Label()
		round.briefing = snapshot[0].ScheduledBriefingAllowed()
	}
	sc.rounds[k] = append(list, round)
}

// ScheduledBriefingTurn reports whether the turn under way in session on machine is a scheduled briefing's own first
// turn, whose notify_user may carry the scheduled-briefing grading exemption.
func (c *Component) ScheduledBriefingTurn(ctx context.Context, machine, session string) bool {
	round, ok := c.LiveRound(machine, session, time.Now())
	if !ok || !round.briefing {
		return false
	}
	items, ok := c.lastTurnItems(ctx, machine, session)
	if !ok {
		return false
	}
	_, turn := splitLastTurn(items)
	return RoundTurn(turn, round.at, round.label)
}

// EndRound forgets the round. A watcher supplies its run so cleanup cannot end its replacement.
func (c *Component) EndRound(machine, session, task string, watched ...ScheduleRun) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	k := RoundKey(machine, session)
	rounds := c.sched.rounds[k]
	if len(watched) > 0 && !slices.ContainsFunc(rounds, func(r schedRound) bool { return r.matchesRun(watched[0]) }) {
		return
	}
	if c.sched.EndedRounds == nil {
		c.sched.EndedRounds = map[string]time.Time{}
	}
	c.sched.EndedRounds[k] = time.Now().UTC()
	list := slices.DeleteFunc(rounds, func(r schedRound) bool { return r.Task == task })
	if len(list) == 0 {
		delete(c.sched.rounds, k)
		return
	}
	c.sched.rounds[k] = list
}

// roundUnderWay: the hub has a live (within RoundTTL) scheduled round under way in session on machine.
func (c *Component) roundUnderWay(machine, session string) bool {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	k := RoundKey(machine, session)
	rounds := c.sched.rounds[k]
	if len(rounds) == 0 {
		return false
	}
	live := c.sched.liveRoundsLocked(machine, session, c.scheduleNow())
	if len(live) == 0 {
		delete(c.sched.rounds, k)
		return false
	}
	if len(live) < len(rounds) {
		c.sched.rounds[k] = live
	}
	return true
}

// LiveRound is the one round the hub has under way in session, false when there is none or more than one (two tasks'
// rounds into one conversation: which turn is whose cannot be told, so neither's trust applies).
func (c *Component) LiveRound(machine, session string, now time.Time) (schedRound, bool) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return c.sched.liveRoundLocked(machine, session, now)
}

func (sc *Schedule) liveRoundLocked(machine, session string, now time.Time) (schedRound, bool) {
	live := sc.liveRoundsLocked(machine, session, now)
	if len(live) != 1 {
		return schedRound{}, false
	}
	return live[0], true
}

func (sc *Schedule) liveRoundsLocked(machine, session string, now time.Time) []schedRound {
	var live []schedRound
	for _, r := range sc.rounds[RoundKey(machine, session)] {
		if now.Sub(r.at) <= RoundTTL {
			live = append(live, r)
		}
	}
	return live
}

// ScheduledRoundOf is the scheduled task whose round the turn task_plan is called in is, from what the hub knows
// (liveRound) and what the conversation says (its latest turn began with that task's own scheduled prompt, sent after
// the round began, and no other message came into it). "" for every other turn.
func (c *Component) ScheduledRoundOf(ctx context.Context, machine, session string) (task Task, ok bool) {
	return c.scheduledRoundFor(ctx, machine, session)
}

// ScheduledInboxTask resolves the scheduled task owning the active turn's prompt for inbox destination defaults.
func (c *Component) ScheduledInboxTask(ctx context.Context, machine, session string) (task Task, ok bool) {
	return c.scheduledRoundFor(ctx, machine, session)
}

func (c *Component) scheduledRoundFor(ctx context.Context, machine, session string) (task Task, ok bool) {
	r, ok := c.LiveRound(machine, session, time.Now())
	if !ok {
		return Task{}, false
	}
	t, ok := c.ScheduledTask(ctx, r.Task)
	if !ok {
		return Task{}, false
	}
	items, read := c.lastTurnItems(ctx, machine, session)
	if !read {
		return Task{}, false
	}
	_, turn := splitLastTurn(items)
	if !RoundTurn(turn, r.at, t.Label()) {
		return Task{}, false
	}
	return t, true
}

// roundEarly is how much earlier than the hub's note of a round its prompt's own time may be (clocks of the hub and
// a machine apart).
const roundEarly = 2 * time.Minute

// RoundTurn: turn (its items, prompt first) began with the scheduled prompt of the task called label (the
// scheduler's message source, which an app's or another conversation's message never carries:
// prompts.MessageSourceText, ProtectUserMessage) written no earlier than the round, and nothing else came into it from
// outside the agent's own work.
func RoundTurn(turn []proto.Item, at time.Time, label string) bool {
	if len(turn) == 0 {
		return false
	}
	prompt := turn[0]
	if prompt.Role != "user" || prompt.Kind != proto.KindText || prompt.Queued || !scheduledPrompt(prompt, label) {
		return false
	}
	if prompt.TS.IsZero() || prompt.TS.Before(at.Add(-roundEarly)) {
		return false
	}
	for _, it := range turn[1:] {
		if it.Role == "user" && it.Kind != proto.KindToolResult && !schedulewatch.IsToolResultMedia(it) {
			return false // a message that came in while it worked, a picture, a notice injected into the turn
		}
	}
	return true
}

// scheduledPrompt: it is the run prompt of the scheduled task called label (patrol or follow-up), by its message
// source.
func scheduledPrompt(it proto.Item, label string) bool {
	src := prompts.ItemSource(it)
	return src != nil && (src.Kind == proto.SourcePatrol || src.Kind == proto.SourceFollowup) && src.Title == label
}

// ---- outside content ----

// TrustedOwnerScheduleRound verifies that session is a live round of an owner-subscribed schedule in its own run
// conversation and that the current turn reads no outside content. onMachine accepts the run machine.
func (c *Component) TrustedOwnerScheduleRound(ctx context.Context, machine, session string, onMachine func(string) bool) (Task, bool) {
	round, ok := c.ScheduledRoundOf(ctx, machine, session)
	if !ok || !round.OwnerSubscribed() {
		return Task{}, false
	}
	owner, err := c.OwnerRunConversation(ctx, round.ID, session, onMachine)
	if err != nil || !owner {
		return Task{}, false
	}
	// The owner must have attested this exact prompt and run location, the task must add no hub content to its
	// prompt (facts/report/state note), its conversation must be proven never to have carried the live snapshot, which
	// the transcript does not show, and the transcript must be free of external content. Everything else waits for Start.
	if round.RunSessionID != session || c.boundRunProof(ctx, round) != runClean ||
		!c.conversationClean(ctx, machine, session, round.Label()) {
		return Task{}, false
	}
	return round, true
}

// UnattendedRunConversation reports whether a scheduled task started session for its runs and the owner did not write its
// current turn. Work handed out there makes it a side supervisor, a role that would start its later plans whatever they
// had read, so without the owner only TrustedOwnerScheduleRound starts them, whatever woke the conversation. The origin
// record also names a conversation its task has let go of; records that cannot be read count as a run.
func (c *Component) UnattendedRunConversation(ctx context.Context, session string, turn TurnProvenance) bool {
	if turn == TurnInteractive {
		return false
	}
	origins, known := c.todoBook.TaskOrigins(ctx)
	origin := origins[session]
	return !known || origin != nil && origin.IsTask()
}

// scheduledTurn: the latest turn in items began with a scheduled/automated prompt (no owner's message started it).
func scheduledTurn(items []proto.Item) bool {
	_, turn := splitLastTurn(items)
	return len(turn) > 0 && isScheduledTurnFirstItem(turn[0])
}

func isScheduledTurnFirstItem(first proto.Item) bool {
	if first.Wake {
		return true
	}
	if src := prompts.ItemSource(first); src != nil {
		switch src.Kind {
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask,
			proto.SourceAutoContinue, proto.SourceWeeklyReview, proto.SourceOwnerWordsProgress,
			proto.SourceMeeting, proto.SourceExtension, proto.SourceNotice,
			proto.SourceConversation, proto.SourceSideConversation, proto.SourceSupervision:
			return true
		}
	}
	return first.Injected != nil && prompts.ItemSource(first) == nil
}

// ScheduledTask is task id as the schedule holds it now.
func (c *Component) ScheduledTask(ctx context.Context, id string) (Task, bool) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, false
	}
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(id); i >= 0 {
		return sc.Tasks[i], true
	}
	return Task{}, false
}

// TurnProvenance is the three-state origin of a conversation's latest turn.
type TurnProvenance struct{ kind uint8 }

var (
	TurnUnknown     = TurnProvenance{0}
	TurnInteractive = TurnProvenance{1}
	TurnScheduled   = TurnProvenance{2}
)

// TurnProvenance classifies the latest turn of session on machine as TurnScheduled (active round or
// definite scheduled/automated prompt, even on a capped page), TurnInteractive (verified non-empty,
// complete, non-truncated ordinary user prompt), or TurnUnknown (unreadable, empty, partial/fallback,
// truncated, or unrecognized source).
func (c *Component) TurnProvenance(ctx context.Context, machine, session string) TurnProvenance {
	return c.latestTurn(ctx, machine, session).prov
}

// turnPageProvenance classifies the latest turn of a page and returns the items it was judged by, the opening one first.
func turnPageProvenance(res proto.TurnOriginPage) (TurnProvenance, []proto.Item) {
	if len(res.Items) == 0 {
		return TurnUnknown, nil
	}
	// When the source supplied an authoritative, complete TurnOrigin on a non-partial/non-fallback read, classify
	// directly from the full turn's opening item and every non-tool-result user item through the tail — even when
	// the single turn exceeded the 2,000-item session.items page cap (#45430). Older nodes omit TurnOrigin and keep
	// the existing fail-closed page-cap path below.
	if !res.Partial && !res.Fallback && res.TurnOrigin != nil {
		return classifyTurnOrigin(res.TurnOrigin), res.TurnOrigin.UserItems
	}
	_, turn := splitLastTurn(res.Items)
	if len(turn) == 0 {
		return TurnUnknown, nil
	}
	first := turn[0]
	// Preserve definite unattended / scheduled provenance BEFORE treating a 2,000-item page cap as unknown.
	if !res.Partial && !res.Fallback && isScheduledTurnFirstItem(first) {
		return TurnScheduled, turn
	}
	if res.Partial || res.Fallback || len(res.Items) >= sharedelegation.HandoffTurnMost {
		return TurnUnknown, turn
	}
	return classifyTurnItems(first, turn), turn
}

func (c *Component) readTurnOriginPage(ctx context.Context, machine, session string) (proto.TurnOriginPage, bool) {
	var res proto.TurnOriginPage
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{
		"session_id": session, "turns": 1, "lazy_images": true,
	}, &res); err != nil {
		return res, false
	}
	return res, true
}

func classifyTurnOrigin(origin *proto.TurnOrigin) TurnProvenance {
	if origin == nil || !origin.Complete || origin.Opening == nil || len(origin.UserItems) == 0 {
		return TurnUnknown
	}
	return classifyTurnItems(*origin.Opening, origin.UserItems)
}

func classifyTurnItems(first proto.Item, turn []proto.Item) TurnProvenance {
	if isScheduledTurnFirstItem(first) {
		return TurnScheduled
	}
	if first.Role != "user" || first.Queued || (first.Kind != proto.KindText && first.Kind != proto.KindImage) {
		return TurnUnknown
	}
	if first.Kind == proto.KindText && strings.TrimSpace(first.Text) == "" {
		return TurnUnknown
	}
	if first.Source != nil || first.Injected != nil || first.From != "" || first.Task != nil || prompts.ItemSource(first) != nil {
		return TurnUnknown
	}
	// Verify no non-owner/injected/wake/peer item entered mid-turn (e.g. a supervision or wake absorbed mid-turn).
	for _, it := range turn {
		if it.Wake {
			return TurnScheduled
		}
		if it.Role != "user" || it.Kind == proto.KindToolResult || it.ToolUseID != "" {
			continue
		}
		if isScheduledTurnFirstItem(it) {
			return TurnScheduled
		}
		if it.Source != nil || it.Injected != nil || it.From != "" || it.Task != nil || prompts.ItemSource(it) != nil {
			return TurnUnknown
		}
	}
	return TurnInteractive
}

// InScheduledTurn reports whether session on machine is definitely in a scheduled turn (active round or
// transcript-confirmed patrol/follow-up prompt).
func (c *Component) InScheduledTurn(ctx context.Context, machine, session string) bool {
	return c.TurnProvenance(ctx, machine, session) == TurnScheduled
}

// ClaudeConversation: session on machine is not known to run another agent than Claude Code, the only one that may
// get the hub-picked conversation id for a round.
func (s *Component) ClaudeConversation(ctx context.Context, machine, session string) bool {
	c, ok := s.host.Session(ctx, machine, session)
	return !ok || c.Agent == "" || c.Agent == "claude"
}
