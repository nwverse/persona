package knowledge

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The organize lane's weekly tidy (docs/assistant/knowledge.md "Weekly tidying of topics (Labs)"). Once a week, on the
// user's Sunday after the day's daily tidy, the lane prepares what a round needs (the topic catalog, the files of the
// round's topics, candidates found without a model, the proposals still waiting or rejected), puts it in a working
// directory under the home of the computer the settings name, and starts a Claude Code session there with ultracode
// (a dynamic workflow: the main session on a strong model, its drafters on the cheap tier, one reviewer with one vote)
// and effort high. The session writes one list of entries into its directory and says how many in its last line; the
// lane reads the file, checks every entry, and writes what holds through the topic organizing interface alone, a dry
// run first, with the fingerprints taken when the inputs were made. In the first round (no grouping the user confirmed,
// no parent the user set) the groups and every topic's parent wait in one pending batch for the user's one
// confirmation; edits inside a topic are written; merges are only ever proposals.
//
// It is a state machine, kb.organizing_weekly, that moves one step a lane run (each a few seconds, never holding the
// lane for the session's forty minutes), and goes on where it was after the hub starts again:
//
//	idle        due: the inputs made and written, the session started  → started
//	started     its row seen (and whether ultracode is on)             → running
//	running     finished (no turn, no workflow or agent running, nobody asked) and still → collecting; or stopped
//	collecting  the list read in chunks, its count checked against the answer, every call dry-run → applying
//	applying    the calls sent, a slice a run                          → idle
//
// The session is a plain Agent session of the user's: they see it and can stop it, and the assistant takes it for
// one of theirs (its triage and close-out questions). A round stopped by the user, timed out, gone, or that cannot be
// read writes nothing. With no computer or launcher in the settings, the computer away, the launcher gone or not a
// Claude terminal launcher, or its Claude Code too old for ultracode, the week is skipped and the state says why; the
// server fills in no computer itself.

const (
	organizeWeeklyKey     = "kb.organizing_weekly"
	organizeWeeklyVersion = 1
	organizeWeeklyEvery   = 7 * 24 * time.Hour
	// organizeWeeklyDir is the rounds' directory under the computer's home (the node lets nothing write into its data
	// directory); a round's directory is <home>/.kb-organizing/<round>.
	organizeWeeklyDir    = ".kb-organizing"
	organizeWeeklyTab    = "kb-organize-"    // the session's tab: this and the round's id
	organizeWeeklyList   = "ops.json"        // the list the session writes in its directory
	organizeWeeklyMarker = "KB-ORGANIZE-OPS" // its answer's last line: this, a colon and the number of entries
	organizeWeeklyTier   = "sonnet"          // the drafters' model, as the workflow script names it
	organizeUltracodeMin = "2.1.284"         // the Claude Code that has ultracode (node/ultracode.go)
	organizeWeeklyRuns   = 30                // rounds kept in the history
	organizeWeeklyWhy    = "weekly tidy"     // the direct batch's why
	// organizeWeeklyFirstW is the first round's pending batch's why: a batch keeps the why of the call that opened it,
	// and a group's own reason would stand for the whole grouping.
	organizeWeeklyFirstW = "weekly tidy: first grouping, for the user to confirm once"
	// A started session that has not shown up by organizeWeeklyStartWait is given up; one that finished stays still
	// for organizeWeeklySettle before it is read; one that waits for someone (a question, a permission) longer than
	// organizeWeeklyStuck is stopped. organizeWeeklyCallWait bounds one call to the computer.
	organizeWeeklyStartWait = 5 * time.Minute
	organizeWeeklySettle    = time.Minute
	organizeWeeklyStuck     = 10 * time.Minute
	organizeWeeklyCallWait  = 30 * time.Second
	// The list is read in chunks of organizeWeeklyChunk, at most organizeWeeklyListMost bytes, and given up after
	// organizeWeeklyReadTries failed reads.
	organizeWeeklyChunk     = 64 << 10
	organizeWeeklyListMost  = 4 << 20
	organizeWeeklyReadTries = 3
	// organizeWeeklySlice is how many interface calls one lane run sends while applying.
	organizeWeeklySlice = 40
)

// The node methods the lane calls that assistantwire names no constant for (docs/protocol/protocol.md "hub ↔ node").
const (
	organizeSessionItem = "session.item"
	organizeSessionStop = "session.stop"
	organizeFileMkdir   = "file.mkdir"
	organizeFileWrite   = "file.write"
	organizeFileChunk   = "file.chunk"
)

// The weekly pass's phases (kb.organizing_weekly's phase).
const (
	organizeWeeklyIdle       = "idle"
	organizeWeeklyStarted    = "started"
	organizeWeeklyRunning    = "running"
	organizeWeeklyCollecting = "collecting"
	organizeWeeklyApplying   = "applying"
)

// Why no round runs (the state's wait, for the knowledge map's line, a later change): a wait before a round that is
// due, or why the week was skipped.
const (
	organizeWeeklyWaitDaily  = "daily_pass"          // today's daily tidy has not run yet
	organizeWeeklyNoMachine  = "machine_unset"       // the settings name no computer or no launcher
	organizeWeeklyUnknown    = "machine_unknown"     // the hub has no such computer
	organizeWeeklyOffline    = "machine_offline"     // it is not online, or does not answer
	organizeWeeklyNoHome     = "machine_home"        // it has not said where its home is
	organizeWeeklyNoModel    = "model_unsupported"   // a model is set and its node takes none
	organizeWeeklyOldClaude  = "claude_too_old"      // its Claude Code has no ultracode
	organizeWeeklyNoLauncher = "launcher_missing"    // the launcher is not on it
	organizeWeeklyNotClaude  = "launcher_not_claude" // the launcher is not a Claude terminal launcher
	organizeWeeklyNothing    = "nothing_new"         // a later round with nothing to look at
	organizeWeeklyNoInputs   = "inputs_unwritten"    // the inputs could not be made or written
	organizeWeeklyManualUsed = "manual_used"         // a second round asked for by hand the same day
)

// How a round ended (the history's outcome).
const (
	organizeWeeklyDone        = "done"
	organizeWeeklyTimedOut    = "timeout"         // past its minutes: stopped, nothing written
	organizeWeeklyStopped     = "stopped"         // the session stopped before it was read: the user's Stop, or it quit
	organizeWeeklyGone        = "session_gone"    // its row is gone
	organizeWeeklyMissing     = "session_missing" // it never showed up
	organizeWeeklyStartFailed = "start_failed"
	organizeWeeklyWaited      = "waiting_on_user" // it waited for someone too long: stopped
	organizeWeeklyTooMany     = "too_many_agents" // it started more agents than the limit: stopped
	organizeWeeklyTurnError   = "turn_error"      // its turn ended in an error
	organizeWeeklyNoList      = "list_missing"
	organizeWeeklyBadList     = "list_invalid"
	organizeWeeklyMiscount    = "count_mismatch" // the answer's count is not the file's, or there is none
	organizeWeeklySwitchedOff = "switched_off"
	organizeWeeklyReadOnly    = "read_only"     // the knowledge base cannot be written
	organizeWeeklyLost        = "phase_unknown" // a phase this version does not know
)

// organizeWeekly is kb.organizing_weekly: the weekly pass's state. Only the organize lane writes it.
type organizeWeekly struct {
	Version int    `json:"version"`
	Phase   string `json:"phase"`
	Wait    string `json:"wait,omitempty"`
	// Week is the user's Sunday (a local date) a round was last due on, run or skipped: that Sunday is done.
	Week string `json:"week,omitempty"`
	// Ended is when the last round ended: the next is due a week after it at the earliest.
	Ended time.Time `json:"ended,omitzero"`
	// Manual is the user's local date of the last round they asked for by hand (one a day).
	Manual string `json:"manual,omitempty"`
	// Marks are every topic as the last finished round left it: a later round looks into the topics that changed.
	Marks map[string]organizeMark `json:"marks,omitempty"`
	Run   *organizeRound          `json:"run,omitempty"`
	Runs  []organizeRoundSummary  `json:"runs,omitempty"`
}

// organizeRound is the round in progress.
type organizeRound struct {
	ID       string    `json:"id"`
	Manual   bool      `json:"manual,omitempty"`
	Began    time.Time `json:"began"`
	Machine  string    `json:"machine"`
	Launcher string    `json:"launcher"`
	Model    string    `json:"model,omitempty"`
	Dir      string    `json:"dir"`
	Session  string    `json:"session"`
	First    bool      `json:"first,omitempty"`
	// Serial is why the session has no workflow: the start refused ultracode and was made again without it.
	Serial string `json:"serial,omitempty"`
	// Topics are the round's topics in order: entries inside a topic are taken only for these.
	Topics []string `json:"topics,omitempty"`
	// Prints are every topic's fingerprint, Max its highest point number, as the inputs were made.
	Prints map[string]string    `json:"prints,omitempty"`
	Max    map[string]int       `json:"max,omitempty"`
	Limits organizeWeeklyLimits `json:"limits"`
	// What the session's row said: whether ultracode is on, the node's note about it, and the most agents it had.
	Ultracode     *bool  `json:"ultracode,omitempty"`
	UltracodeNote string `json:"ultracode_note,omitempty"`
	Agents        int    `json:"agents,omitempty"`
	// Quiet is when the row was first seen finished, Blocked when it was first seen waiting for someone.
	Quiet   time.Time `json:"quiet,omitzero"`
	Blocked time.Time `json:"blocked,omitzero"`
	Tries   int       `json:"tries,omitempty"` // reads of the list that failed
	// Plan is the calls the list became, Next the next to send; Batch is the direct batch, Pending the first round's
	// pending one.
	Plan    []organizeWeeklyCall `json:"plan,omitempty"`
	Next    int                  `json:"next,omitempty"`
	Batch   string               `json:"batch,omitempty"`
	Pending string               `json:"pending,omitempty"`
	Tally   organizeWeeklyTally  `json:"tally"`
}

// organizeWeeklyTally is what a round did with its list.
type organizeWeeklyTally struct {
	Listed   int            `json:"listed,omitempty"`   // entries in the list
	Refused  int            `json:"refused,omitempty"`  // entries the lane refused before sending anything (Reasons)
	Applied  int            `json:"applied,omitempty"`  // edits written
	Pending  int            `json:"pending,omitempty"`  // edits kept for the user's one confirmation
	Proposed int            `json:"proposed,omitempty"` // merges proposed
	Dropped  int            `json:"dropped,omitempty"`  // edits the interface refused
	Stale    int            `json:"stale,omitempty"`    // calls given up: their topic changed since the inputs were made
	Failed   int            `json:"failed,omitempty"`   // calls that failed
	Reasons  map[string]int `json:"reasons,omitempty"`  // why the lane refused entries
}

// organizeRoundSummary is one round, or one skipped week, in the history (the last organizeWeeklyRuns).
type organizeRoundSummary struct {
	ID      string              `json:"id,omitempty"`
	Outcome string              `json:"outcome"`          // done, how it was given up, or skipped
	Reason  string              `json:"reason,omitempty"` // a skip's
	Began   time.Time           `json:"began"`
	Ended   time.Time           `json:"ended"`
	Manual  bool                `json:"manual,omitempty"`
	Machine string              `json:"machine,omitempty"`
	Session string              `json:"session,omitempty"`
	First   bool                `json:"first,omitempty"`
	Serial  bool                `json:"serial,omitempty"`
	Topics  int                 `json:"topics,omitempty"`
	Agents  int                 `json:"agents,omitempty"`
	Batch   string              `json:"batch,omitempty"`
	Pending string              `json:"pending,omitempty"`
	Tally   organizeWeeklyTally `json:"tally"`
}

// organizeWeeklyState is the stored state, read once.
func (c *Component) organizeWeeklyState(ctx context.Context, r *kbOrganizeRuns) (*organizeWeekly, error) {
	if r.weekly != nil {
		return r.weekly, nil
	}
	st := c.host.Store()
	if st == nil {
		return nil, errKBOrganizingNoDB
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, organizeWeeklyKey, &raw)
	if err != nil {
		return nil, err
	}
	w := &organizeWeekly{Version: organizeWeeklyVersion, Phase: organizeWeeklyIdle}
	if found && len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, w); err != nil {
			return nil, err
		}
	}
	if w.Run == nil {
		w.Phase = organizeWeeklyIdle
	}
	r.weekly = w
	c.organizeWeeklyMirror(w)
	return w, nil
}

// organizeWeeklySave stores the state; a failure is logged and the pass goes on from memory.
func (c *Component) organizeWeeklySave(ctx context.Context, r *kbOrganizeRuns) {
	w := r.weekly
	if w == nil {
		return
	}
	c.organizeWeeklyMirror(w)
	st := c.host.Store()
	if st == nil {
		return
	}
	w.Version = organizeWeeklyVersion
	if err := st.PutSetting(ctx, organizeWeeklyKey, w); err != nil {
		c.host.Logf("kb: organize: the weekly state was not saved: %v", err)
	}
}

// organizeWeeklyMirror tells the routes what the lane knows: a round is in progress, and the day of the last manual one.
func (c *Component) organizeWeeklyMirror(w *organizeWeekly) {
	c.kb.organizing.busy.Store(w.Run != nil)
	manual := w.Manual
	c.kb.organizing.manual.Store(&manual)
}

// organizeWeeklyWait records why no round runs, when that changed, and says the lane did nothing.
func (c *Component) organizeWeeklyWait(ctx context.Context, r *kbOrganizeRuns, reason string) bool {
	if w := r.weekly; w != nil && w.Wait != reason {
		w.Wait = reason
		c.organizeWeeklySave(ctx, r)
	}
	return false
}

// organizeWeeklyStop is a round given up by the switches being turned off (or the topics): its session is stopped as
// the user's (they turned it off), and it writes nothing. It reports whether there was a round.
func (c *Component) organizeWeeklyStop(ctx context.Context, r *kbOrganizeRuns) bool {
	w, err := c.organizeWeeklyState(ctx, r)
	if err != nil || w.Run == nil {
		return false
	}
	c.organizeWeeklyEnd(ctx, r, organizeWeeklySwitchedOff, proto.StopUser)
	return true
}

// organizeWeeklyStep moves the round in progress one step, if there is one (busy: the daily tidy waits for it). A
// round the switches no longer allow is stopped, and the daily tidy goes on.
func (c *Component) organizeWeeklyStep(ctx context.Context, e *kb.Engine, r *kbOrganizeRuns, set kbOrganizingDoc) (busy, worked bool) {
	w, err := c.organizeWeeklyState(ctx, r)
	if err != nil {
		c.host.Logf("kb: organize: the weekly state does not read, both passes wait: %v", err)
		return true, false
	}
	if w.Run == nil {
		return false, false
	}
	if !set.weeklyOn() {
		c.organizeWeeklyEnd(ctx, r, organizeWeeklySwitchedOff, proto.StopUser)
		return false, true
	}
	switch w.Phase {
	case organizeWeeklyStarted:
		c.organizeWeeklySeen(ctx, r)
	case organizeWeeklyRunning:
		c.organizeWeeklyRunningStep(ctx, r)
	case organizeWeeklyCollecting:
		c.organizeWeeklyCollect(ctx, e, r)
	case organizeWeeklyApplying:
		c.organizeWeeklyApply(ctx, e, r)
	default: // a phase this version does not know: the round is let go, nothing of it written
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyLost, proto.StopTimeout)
	}
	return true, true
}

// organizeWeeklyDue says whether a scheduled round is due: on the user's Sunday from organizeFrom, once that Sunday,
// and a week after the last round ended at the earliest. week is that Sunday.
func organizeWeeklyDue(w *organizeWeekly, now, local time.Time) (week string, due bool) {
	if local.Weekday() != time.Sunday || local.Hour() < organizeFrom {
		return "", false
	}
	week = local.Format(time.DateOnly)
	if w.Week == week || !w.Ended.IsZero() && now.Sub(w.Ended) < organizeWeeklyEvery {
		return week, false
	}
	return week, true
}

// organizeDailySettled: the daily tidy has been through today (local's day): done, switched on today (its first look
// is the day's), or it looked and found nothing new.
func organizeDailySettled(st *organizeDaily, local time.Time) bool {
	if st == nil {
		return false
	}
	day, loc := local.Format(time.DateOnly), local.Location()
	switch {
	case st.Today.Day == day && st.Today.Done:
		return true
	case !st.Baseline.IsZero() && st.Baseline.In(loc).Format(time.DateOnly) == day:
		return true
	}
	return st.Wait == organizeWaitContent && !st.Checked.IsZero() && st.Checked.In(loc).Format(time.DateOnly) == day
}

// organizeWeeklyBegin starts a round when one is due (or the user asked for one): the lane is idle, the switches are
// on, it is the user's Sunday after the day's daily tidy (not for a round asked for by hand), the topics lane has no
// work left and the user is not at their topics. A week whose computer will not do is skipped, saying why. It reports
// whether it did anything.
func (c *Component) organizeWeeklyBegin(ctx context.Context, e *kb.Engine, r *kbOrganizeRuns, set kbOrganizingDoc) bool {
	w, err := c.organizeWeeklyState(ctx, r)
	if err != nil || w.Run != nil || !set.weeklyOn() {
		return false
	}
	asked := c.kb.organizing.asked.Swap(0) // the user's "now": put back below when the round has to wait
	keep := func() { c.kb.organizing.asked.CompareAndSwap(0, asked) }
	loc, ok := c.host.SavedZone(ctx)
	if !ok {
		keep()
		return false
	}
	now := r.now()
	local := now.In(loc)
	today := local.Format(time.DateOnly)
	manual := asked != 0
	if manual && w.Manual == today {
		manual = false
		c.organizeWeeklyWait(ctx, r, organizeWeeklyManualUsed)
	}
	week, due := organizeWeeklyDue(w, now, local)
	if !due && !manual {
		return false
	}
	wait := func(reason string) bool {
		if manual {
			keep()
		}
		return c.organizeWeeklyWait(ctx, r, reason)
	}
	switch at := e.TopicEditedByUserAt(); {
	case !manual && !organizeDailySettled(r.state, local):
		return wait(organizeWeeklyWaitDaily)
	case r.topics == nil || !r.topics.settled():
		return wait(organizeWaitTopics)
	case !at.IsZero() && now.Sub(at) >= 0 && now.Sub(at) < organizeQuiet:
		return wait(organizeWaitUser)
	}
	skip := func(reason string) bool {
		if due { // the Sunday is done; a round asked for by hand that is skipped leaves the day's one to the user
			w.Week = week
		}
		w.Wait = reason
		organizeWeeklyHistory(w, organizeRoundSummary{Outcome: "skipped", Reason: reason, Began: now.UTC(), Ended: now.UTC(),
			Manual: manual, Machine: set.Machine})
		c.organizeWeeklySave(ctx, r)
		c.host.Logf("kb: organize: the weekly tidy skips this week: %s", reason)
		return true
	}
	dev, reason := c.organizeWeeklyMachine(ctx, set)
	if reason != "" {
		return skip(reason)
	}
	id := organizeWeeklyRoundID(local)
	in, err := c.organizeWeeklyInputs(e, set, w, id)
	switch {
	case err != nil:
		c.host.Logf("kb: organize: the weekly inputs were not made: %v", err)
		return skip(organizeWeeklyNoInputs)
	case !in.work:
		return skip(organizeWeeklyNothing)
	}
	dir := organizeJoin(dev.Home, organizeWeeklyDir, id)
	if err := c.organizeWeeklyPut(ctx, set.Machine, dev.Home, id, in.files); err != nil {
		c.host.Logf("kb: organize: the weekly inputs were not written to %s: %v", set.Machine, err)
		return skip(organizeWeeklyNoInputs)
	}
	run := &organizeRound{ID: id, Manual: manual, Began: now.UTC(), Machine: set.Machine, Launcher: set.Launcher,
		Model: set.Model, Dir: dir, Session: organizeUUID(), First: in.first, Topics: in.topics, Prints: in.prints,
		Max: in.max, Limits: in.limits}
	if due {
		w.Week = week
	}
	if manual {
		w.Manual = today
	}
	w.Run, w.Phase, w.Wait = run, organizeWeeklyStarted, ""
	c.organizeWeeklySave(ctx, r) // before the start: a hub that stops now finds the session by its id
	c.organizeWeeklyStart(ctx, r)
	return true
}

// organizeWeeklyMachine checks the computer and launcher the settings name, as the week's round needs them: online, a
// home, the launcher there and a Claude terminal launcher, a Claude Code that has ultracode (when it says its
// version). reason is why the week is skipped, "" when it is not.
func (c *Component) organizeWeeklyMachine(ctx context.Context, set kbOrganizingDoc) (assistantwire.Device, string) {
	if set.Machine == "" || set.Launcher == "" {
		return assistantwire.Device{}, organizeWeeklyNoMachine
	}
	dev, ok := c.host.Device(ctx, set.Machine)
	switch {
	case !ok:
		return dev, organizeWeeklyUnknown
	case !dev.Online || !dev.Reachable:
		return dev, organizeWeeklyOffline
	case dev.Home == "":
		return dev, organizeWeeklyNoHome
	case set.Model != "" && !dev.ModelConfiguration:
		return dev, organizeWeeklyNoModel
	case !organizeUltracodeVersion(dev.ClaudeVersion):
		return dev, organizeWeeklyOldClaude
	}
	var list struct {
		Launchers []organizeLauncher `json:"launchers"`
	}
	cctx, cancel := context.WithTimeout(ctx, organizeWeeklyCallWait)
	defer cancel()
	if err := c.host.Call(cctx, set.Machine, assistantwire.DeviceLaunchersList, map[string]any{}, &list); err != nil {
		return dev, organizeWeeklyOffline
	}
	for _, l := range list.Launchers {
		if l.Name == set.Launcher {
			if !l.claudeTerminal() {
				return dev, organizeWeeklyNotClaude
			}
			return dev, ""
		}
	}
	return dev, organizeWeeklyNoLauncher
}

// organizeLauncher is a launcher as launchers.list lists it: the agent it starts, and where it comes from.
type organizeLauncher struct {
	Name      string `json:"name"`
	Source    string `json:"source,omitempty"`
	Agent     string `json:"agent,omitempty"`
	AgentType string `json:"agent_type,omitempty"`
}

// claudeTerminal: it starts Claude Code in a terminal, which ultracode needs (not Claude's desktop app, not a
// runtime's). The same test as the models' IsTerminalLauncherSource (assistant/models/launch_catalog.go), which this
// component does not import.
func (l organizeLauncher) claudeTerminal() bool {
	agent := cmp.Or(l.AgentType, l.Agent)
	if agent == "" { // an older node that does not say: the node's own guess by name (node/start_agent.go)
		agent = "claude"
		if l.Name == "codex" || l.Name == "traex" || l.Name == "omp" {
			agent = l.Name
		}
	}
	if agent != "claude" {
		return false
	}
	switch proto.CanonicalLauncherSource(l.Source) {
	case "", "zshrc", "path", "persona", "builtin":
		return true
	}
	return false
}

// organizeUltracodeVersion: a Claude Code of this version has ultracode, or it does not say (the node decides).
func organizeUltracodeVersion(version string) bool {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" {
		return true
	}
	parse := func(s string) ([3]int, bool) {
		var out [3]int
		parts := strings.SplitN(strings.SplitN(strings.SplitN(s, "+", 2)[0], "-", 2)[0], ".", 3)
		if len(parts) != 3 {
			return out, false
		}
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil {
				return out, false
			}
			out[i] = n
		}
		return out, true
	}
	got, ok := parse(v)
	if !ok {
		return true // not a version this reads: the node decides
	}
	want, _ := parse(organizeUltracodeMin)
	for i := range got {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}

// organizeWeeklyRoundID names a round: w, the user's local date, and six hex digits.
func organizeWeeklyRoundID(local time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return "w" + local.Format("20060102") + "-" + hex.EncodeToString(b[:])
}

// organizeUUID is a version 4 UUID: the session's id, which the lane names so it finds the session by it.
func organizeUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// organizeJoin joins a path of the computer's: its home, then names, with the home's own separator.
func organizeJoin(home string, names ...string) string {
	sep := "/"
	if strings.Contains(home, `\`) && !strings.Contains(home, "/") {
		sep = `\`
	}
	out := strings.TrimRight(home, sep)
	for _, n := range names {
		out += sep + n
	}
	return out
}

// organizeCall is one call to the computer, bounded.
func (c *Component) organizeCall(ctx context.Context, machine, method string, params, out any) error {
	cctx, cancel := context.WithTimeout(ctx, organizeWeeklyCallWait)
	defer cancel()
	return c.host.Call(cctx, machine, method, params, out)
}

// organizeWeeklyPut writes a round's inputs into its directory under the computer's home: file.mkdir for the
// directories, file.write for each file (text, each well under the node's 4 MB).
func (c *Component) organizeWeeklyPut(ctx context.Context, machine, home, id string, files []organizeWeeklyFile) error {
	base := organizeJoin(home, organizeWeeklyDir)
	dir := organizeJoin(home, organizeWeeklyDir, id)
	for _, d := range [][2]string{{home, organizeWeeklyDir}, {base, id}, {dir, "topics"}} {
		err := c.organizeCall(ctx, machine, organizeFileMkdir, map[string]any{"dir": d[0], "name": d[1]}, nil)
		if re := (*rpc.Error)(nil); err != nil && !(errors.As(err, &re) && re.Code == proto.CodeExists) {
			return fmt.Errorf("mkdir %s: %w", d[1], err)
		}
	}
	for _, f := range files {
		path := organizeJoin(dir, strings.Split(f.name, "/")...)
		if err := c.organizeCall(ctx, machine, organizeFileWrite, map[string]any{"path": path, "text": f.text, "create": true}, nil); err != nil {
			return fmt.Errorf("write %s: %w", f.name, err)
		}
	}
	return nil
}

// organizeWeeklyPrompt is the round's first message: with its workflow, or (serial) without one.
func (c *Component) organizeWeeklyPrompt(ctx context.Context, run *organizeRound, serial bool) string {
	return prompts.RenderKBOrganizeWeekly(prompts.KBOrganizeWeekly{
		Language: c.organizeLanguage(), Owner: c.host.Owner(ctx), Run: run.ID, First: run.First, Serial: serial,
		Topics: run.Topics, SerialTopics: run.Limits.SerialTopics, MaxAgents: run.Limits.Agents, MaxOps: run.Limits.Ops,
		MaxMerges: run.Limits.Merges, Minutes: run.Limits.Minutes, Model: organizeWeeklyTier, List: organizeWeeklyList,
		Marker: organizeWeeklyMarker,
	})
}

// organizeWeeklyStart starts the round's session: session.start on the computer, in the round's directory, with
// ultracode, effort high and acceptEdits (it writes its list there without asking), a tab and a title of its own and
// the session id the lane chose; no attachments (the inputs are files in its directory). A start refused for ultracode
// (ultracode_unsupported, node_outdated: both before anything starts) goes again once without it, as a round with
// no workflow, on fewer topics. A start whose answer was lost is looked for by its id at the next step.
func (c *Component) organizeWeeklyStart(ctx context.Context, r *kbOrganizeRuns) {
	run := r.weekly.Run
	title := i18n.T(c.host.OwnerLanguage(), "assistant-kb_organizing.weekly_title")
	params := map[string]any{
		"cwd": run.Dir, "prompt": c.organizeWeeklyPrompt(ctx, run, false), "launcher": run.Launcher,
		"effort": "high", "ultracode": true, "permission_mode": "acceptEdits",
		"tab_name": organizeWeeklyTab + run.ID, "title": title, "session_id": run.Session, "async": true,
	}
	if run.Model != "" {
		params["model"] = run.Model
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	err := c.organizeCall(ctx, run.Machine, assistantwire.DeviceSessionStart, params, &res)
	if why, refused := organizeUltracodeRefused(err); refused {
		run.Serial = cmp.Or(why, "ultracode refused")
		run.Topics = run.Topics[:min(len(run.Topics), run.Limits.SerialTopics)]
		delete(params, "ultracode")
		params["prompt"] = c.organizeWeeklyPrompt(ctx, run, true)
		c.host.Logf("kb: organize: the weekly session takes no ultracode (%s): it starts again without a workflow, on %d topic(s)", run.Serial, len(run.Topics))
		res.Session = proto.Session{}
		err = c.organizeCall(ctx, run.Machine, assistantwire.DeviceSessionStart, params, &res)
	}
	var refusal *rpc.Error
	switch {
	case err == nil && res.Session.StartError != "":
		c.host.Logf("kb: organize: the weekly session did not start: %s", res.Session.StartError)
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyStartFailed, "")
		return
	case err == nil:
		if id := res.Session.SessionID; id != "" && id != run.Session { // a node that names its own: this answer says which
			run.Session = id
		}
		c.host.Logf("kb: organize: the weekly round %s started on %s (%d topic(s), first %v)", run.ID, run.Machine, len(run.Topics), run.First)
	case errors.As(err, &refusal):
		c.host.Logf("kb: organize: the weekly session was refused: %s", refusal.Code)
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyStartFailed, "")
		return
	default: // no answer: it may have started under its id, which the next step looks for
		c.host.Logf("kb: organize: the weekly session's start did not answer (%v): looking for it by its id", err)
	}
	c.organizeWeeklySave(ctx, r)
}

// organizeUltracodeRefused: err is the node's (or the devices') refusal of ultracode on a start, and the reason it gave.
func organizeUltracodeRefused(err error) (string, bool) {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "ultracode_unsupported" && re.Code != proto.CodeNodeOutdated {
		return "", false
	}
	return re.Code + ": " + re.Message, true
}

// organizeWeeklyRow reads the round's session as the computer lists it (the row the apps get). read false: the list
// could not be read; found false (read): the computer has no such session, or only a deleted one.
func (c *Component) organizeWeeklyRow(ctx context.Context, run *organizeRound) (row proto.Session, read, found bool) {
	rows, err := c.host.Sessions(ctx, run.Machine)
	if err != nil {
		return proto.Session{}, false, false
	}
	for _, s := range rows {
		if s.SessionID == run.Session && !s.IsDeleted() {
			return s, true, true
		}
	}
	return proto.Session{}, true, false
}

// organizeWeeklyLate: the round is past its minutes.
func (r *kbOrganizeRuns) organizeWeeklyLate(run *organizeRound) bool {
	return r.now().Sub(run.Began) > time.Duration(run.Limits.Minutes)*time.Minute
}

// organizeWeeklySeen is the started step: the session's row, once it is there and done starting, says whether
// ultracode is on (the row is the evidence, not the start's answer); then the round runs.
func (c *Component) organizeWeeklySeen(ctx context.Context, r *kbOrganizeRuns) {
	run := r.weekly.Run
	row, read, found := c.organizeWeeklyRow(ctx, run)
	switch {
	case r.organizeWeeklyLate(run):
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyTimedOut, proto.StopTimeout)
	case !read:
	case !found:
		if r.now().Sub(run.Began) > organizeWeeklyStartWait {
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyMissing, "")
		}
	case row.StartError != "":
		c.host.Logf("kb: organize: the weekly session did not start: %s", row.StartError)
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyStartFailed, "")
	case row.Starting:
	default:
		run.Ultracode, run.UltracodeNote = row.Ultracode, row.UltracodeNote
		if run.Serial == "" && (row.Ultracode == nil || !*row.Ultracode) {
			c.host.Logf("kb: organize: the weekly session's row does not say ultracode is on (%s): its prompt has it do the round without a workflow then", cmp.Or(row.UltracodeNote, "no note"))
		}
		r.weekly.Phase = organizeWeeklyRunning
		c.organizeWeeklySave(ctx, r)
	}
}

// organizeRowStopped: the session's agent is not there any more: stopped by the user, or it quit.
func organizeRowStopped(row proto.Session) bool {
	if row.Capabilities != nil && row.Capabilities.StopCause.UserStopped() {
		return true
	}
	return row.Status == proto.StatusOffline || row.Status == proto.StatusInterrupted
}

// organizeRowWaits: the session waits for someone (a question, a permission, a dialog).
func organizeRowWaits(row proto.Session) bool {
	return row.Status == proto.StatusBlocked || row.PendingInteractions > 0
}

// organizeRowFinished: its turn is over and nothing of it runs in the background: no workflow, no subagent, no
// background agent or workflow task (fleetstate.BackgroundIsWork, which this component does not import), and nobody is
// asked anything.
func organizeRowFinished(row proto.Session) bool {
	if row.Starting || row.PendingInteractions > 0 || row.Status != proto.StatusIdle && row.Status != proto.StatusDone {
		return false
	}
	for _, a := range row.Subagents {
		if a.Running {
			return false
		}
	}
	for _, wf := range row.Workflows {
		if wf.Running || wf.Status == proto.WorkflowRunning {
			return false
		}
	}
	for _, t := range row.Background {
		if t.Kind == proto.BackgroundTaskKindAgent || t.Kind == proto.BackgroundTaskKindWorkflow {
			return false
		}
	}
	return true
}

// organizeRowAgents is how many agents the session started: its subagents and its workflows' agents.
func organizeRowAgents(row proto.Session) int {
	n := len(row.Subagents)
	for _, wf := range row.Workflows {
		n += wf.AgentsStarted
	}
	return n
}

// organizeWeeklyRunningStep is the running step: the round ends when the session is finished and has stayed so; it
// is given up when the session is gone or stopped, and stopped when it runs past its minutes, starts more agents than
// it may, or waits for someone too long.
func (c *Component) organizeWeeklyRunningStep(ctx context.Context, r *kbOrganizeRuns) {
	run := r.weekly.Run
	now := r.now()
	row, read, found := c.organizeWeeklyRow(ctx, run)
	if found {
		run.Agents = max(run.Agents, organizeRowAgents(row))
	}
	switch {
	case read && !found:
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyGone, "")
	case found && organizeRowStopped(row):
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyStopped, "")
	case r.organizeWeeklyLate(run):
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyTimedOut, proto.StopTimeout)
	case !read: // the computer away for a while: the minutes still run
	case run.Agents > run.Limits.Agents:
		c.organizeWeeklyEnd(ctx, r, organizeWeeklyTooMany, proto.StopTimeout)
	case organizeRowWaits(row):
		run.Quiet = time.Time{}
		switch {
		case run.Blocked.IsZero():
			run.Blocked = now.UTC()
			c.organizeWeeklySave(ctx, r)
		case now.Sub(run.Blocked) >= organizeWeeklyStuck:
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyWaited, proto.StopTimeout)
		}
	case organizeRowFinished(row):
		run.Blocked = time.Time{}
		switch {
		case row.TurnError != "" && !row.TurnErrorResumes:
			c.organizeWeeklyEnd(ctx, r, organizeWeeklyTurnError, "")
		case run.Quiet.IsZero():
			run.Quiet = now.UTC()
			c.organizeWeeklySave(ctx, r)
		case now.Sub(run.Quiet) >= c.organizeWeeklySettle(ctx):
			r.weekly.Phase = organizeWeeklyCollecting
			c.organizeWeeklySave(ctx, r)
		}
	default: // working
		if !run.Quiet.IsZero() || !run.Blocked.IsZero() {
			run.Quiet, run.Blocked = time.Time{}, time.Time{}
			c.organizeWeeklySave(ctx, r)
		}
	}
}

// organizeWeeklySettle is how long a finished turn stays still before the round reads it: the hub's own patience
// (Hello's done_delay_ms) when it is longer than organizeWeeklySettle.
func (c *Component) organizeWeeklySettle(ctx context.Context) time.Duration {
	return max(organizeWeeklySettle, time.Duration(c.host.Hello(ctx).DoneDelayMS)*time.Millisecond)
}

// organizeWeeklyEnd ends the round in progress with outcome; stop, when it is not "", stops its session first
// (session.stop: timeout for the lane's own stops, as the supervision's; the user's for their switch). Every round
// ends the week; only a round that is done moves the marks.
func (c *Component) organizeWeeklyEnd(ctx context.Context, r *kbOrganizeRuns, outcome string, stop proto.StopCause) {
	w := r.weekly
	run := w.Run
	if run == nil {
		return
	}
	if stop != "" && (w.Phase == organizeWeeklyStarted || w.Phase == organizeWeeklyRunning) {
		params := map[string]any{"session_id": run.Session}
		if stop == proto.StopTimeout {
			params["stop_cause"] = string(proto.StopTimeout)
		}
		if err := c.organizeCall(ctx, run.Machine, organizeSessionStop, params, nil); err != nil {
			c.host.Logf("kb: organize: the weekly session was not stopped: %v", err)
		}
	}
	now := r.now().UTC()
	organizeWeeklyHistory(w, organizeRoundSummary{ID: run.ID, Outcome: outcome, Began: run.Began, Ended: now, Manual: run.Manual,
		Machine: run.Machine, Session: run.Session, First: run.First, Serial: run.Serial != "", Topics: len(run.Topics),
		Agents: run.Agents, Batch: run.Batch, Pending: run.Pending, Tally: run.Tally})
	w.Run, w.Phase, w.Ended, w.Wait = nil, organizeWeeklyIdle, now, ""
	c.organizeWeeklySave(ctx, r)
	t := run.Tally
	c.host.Logf("kb: organize: the weekly round %s ended: %s; %d entr(ies) listed, %d refused, %d edit(s) written, %d kept for the user, %d merge(s) proposed, %d refused by the interface, %d call(s) given up as changed, %d failed",
		run.ID, outcome, t.Listed, t.Refused, t.Applied, t.Pending, t.Proposed, t.Dropped, t.Stale, t.Failed)
}

// organizeWeeklyHistory puts a round (or a skipped week) first in w's history.
func organizeWeeklyHistory(w *organizeWeekly, s organizeRoundSummary) {
	w.Runs = append([]organizeRoundSummary{s}, w.Runs...)
	if len(w.Runs) > organizeWeeklyRuns {
		w.Runs = w.Runs[:organizeWeeklyRuns]
	}
}

// ---- the routes ----

// kbOrganizeWeeklyRoutes are the weekly pass's: where it stands, and a round asked for now.
//
//	GET  /api/v1/kb/organizing/run   the weekly state: phase, why it waits, the round in progress, the history
//	POST /api/v1/kb/organizing/run   a round now (once a day): 202, the lane takes it at its next run
//
// Both are the user's alone.
func (c *Component) kbOrganizeWeeklyRoutes() {
	c.route("GET /api/v1/kb/organizing/run", c.getKBOrganizeRun)
	c.route("POST /api/v1/kb/organizing/run", c.postKBOrganizeRun)
}

func (c *Component) getKBOrganizeRun(w http.ResponseWriter, r *http.Request) {
	if !c.full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-kb_organizing.forbidden"))
		return
	}
	st := c.host.Store()
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errKBOrganizingNoDB)
		return
	}
	var state organizeWeekly
	found, err := st.Setting(r.Context(), organizeWeeklyKey, &state)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if !found || state.Phase == "" {
		state.Phase = organizeWeeklyIdle
	}
	state.Marks = nil // the lane's own bookkeeping, not what the map shows
	if run := state.Run; run != nil {
		run.Prints, run.Max, run.Plan = nil, nil, nil
	}
	apierr.WriteJSON(w, state)
}

func (c *Component) postKBOrganizeRun(w http.ResponseWriter, r *http.Request) {
	if !c.full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-kb_organizing.forbidden"))
		return
	}
	doc, err := c.organizingDoc(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	k := &c.kb.organizing
	now := time.Now()
	if k.clock != nil {
		now = k.clock()
	}
	today := ""
	if loc, ok := c.host.SavedZone(r.Context()); ok {
		today = now.In(loc).Format(time.DateOnly)
	}
	switch last := k.manual.Load(); {
	case !doc.weeklyOn():
		apierr.Write(w, http.StatusConflict, i18n.Err("assistant-kb_organizing.weekly_off"))
	case k.busy.Load():
		apierr.Write(w, http.StatusConflict, i18n.Err("assistant-kb_organizing.run_busy"))
	case last != nil && today != "" && *last == today:
		apierr.Write(w, http.StatusConflict, i18n.Err("assistant-kb_organizing.run_used"))
	default:
		k.asked.Store(time.Now().UnixNano())
		c.kbKick()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"asked": true})
	}
}
