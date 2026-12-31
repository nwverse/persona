package assistant

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Codes of a rewind that did not happen (a dialog_open / input_draft refusal keeps its own).
const (
	rewindBusy        = "rewind_busy"
	rewindUnsupported = "rewind_unsupported"
	rewindNothing     = "rewind_nothing"
	rewindMismatch    = "rewind_mismatch"
	rewindFailed      = "rewind_failed"
)

const RestoreConversation = "conversation"
const rewindTotalLimit = 90 * time.Second

func rewindError(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// RewindRequest is the target and preconditions the caller confirmed.
type RewindRequest struct {
	prompt, targetItemID                       string
	occurrence                                 int
	promptsAfter                               *int
	restore, expectedHistory, expectedBoundary string
	reason                                     proto.RewindReason
	stop, reportCut                            bool
}

// RewindTo identifies a stable item or the prompt and its position from the end.
func RewindTo(target, prompt string, occurrence int, after *int) RewindRequest {
	return RewindRequest{targetItemID: target, prompt: prompt, occurrence: occurrence, promptsAfter: after}
}

func (o RewindRequest) Expect(history, boundary string) RewindRequest {
	o.expectedHistory, o.expectedBoundary = history, boundary
	return o
}

func (o RewindRequest) Confirm(restore string, reason proto.RewindReason, stop, report bool) RewindRequest {
	o.restore, o.reason, o.stop, o.reportCut = restore, reason, stop, report
	return o
}

func (o RewindRequest) Check(st record.View, guest, visitor, inbox bool) error {
	if o.restore != RestoreConversation {
		return rewindError(rewindUnsupported, "Assistant conversations only support conversation-only rewind.")
	}
	if guest {
		return rewindError(rewindUnsupported, "Guest conversations cannot be rewound.")
	}
	if visitor || st.Visitor() {
		return rewindError(rewindUnsupported, "Visitor conversations cannot be rewound.")
	}
	if inbox || st.Origin() == "inbox" {
		return rewindError(rewindUnsupported, "Inbox conversations cannot be rewound.")
	}
	if st.SegmentRetired() {
		return rewindError(proto.CodeRewindRetiredSegment, "Messages from before switching engines or computers cannot be rewound.")
	}
	return nil
}

func (rs *Recoveries) ForRewind(o *Owner, id string) (*Process, error) {
	p, recovering := rs.Session(o, id)
	if recovering {
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	return p, nil
}

func UnsupportedRewind() error {
	return rewindError(rewindUnsupported, "This assistant launcher does not support rewinding yet.")
}

// ClaudeRewindIO reads the local launcher and transcript and updates the
// node's cached context. The record and process state stay with their owners.
type ClaudeRewindIO interface {
	Transcript(string) (*transcript.File, error)
	FreshClaudeVersion(context.Context) string
	RewindActivity(*Process) bool

	ResetRewindContext(id string, clearWarm bool)
	RewindDirectory(*transcript.File) string
	SendHeld(context.Context, string) error
}

// Rewinds combines the process generation, the session queues and the store for one connection.
type Rewinds struct {
	seat                Seat
	rows                *record.Store
	recoveries          *Recoveries
	sessions            *sessionassistant.Sessions
	settle, grace, kill time.Duration
}

func (s Seat) Rewinds(rows *record.Store, recoveries *Recoveries, sessions *sessionassistant.Sessions, settle, grace, kill time.Duration) Rewinds {
	return Rewinds{s, rows, recoveries, sessions, settle, grace, kill}
}

// ClaudeCut has committed its pending anchor and inputs. The output writer
// applies the cut under its per-session push fence before publishing the delta.
type ClaudeCut struct {
	file   *transcript.File
	plan   transcript.RewindPlan
	shown  []proto.Item
	report bool
}

func (d Rewinds) Claude(ctx context.Context, id string, o RewindRequest, io ClaudeRewindIO) (*ClaudeCut, error) {
	if d.sessions.Execution().LosesRewinds() { // as before any point could be chosen: a cut or a held message would not outlive this node
		o.reason, o.stop, o.expectedBoundary = proto.RewindReasonEdit, false, ""
	}

	p, err := d.recoveries.ForRewind(d.seat.owner, id)
	if err != nil {
		return nil, err
	}
	version, alive, busy := "", p != nil && p.Alive(), false
	if alive {
		var rewinds bool
		if version, busy, rewinds = p.RewindState(); !rewinds {
			return nil, UnsupportedRewind()
		}
		if busy = busy || io.RewindActivity(p) || p.Occupied(); busy && !o.stop {
			return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
		}
	}

	f, err := io.Transcript(id)
	if err != nil {
		return nil, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	if _, _, err := f.RefreshSpan(); err != nil {
		return nil, rewindError(rewindFailed, "Could not read the conversation history: %v", err)
	}
	if version == "" {
		if tr, err := ParseRoundAnchor(f.Where()); err == nil {
			version = tr.Version()
		}
	}
	if version == "" { // a current one: the pending rewind saved below stays when Claude Code refuses its anchor
		version = io.FreshClaudeVersion(ctx)
	}
	if !termhost.VersionAtLeast(version, W123RoundMinClaude) {
		return nil, rewindError(rewindUnsupported, "Rewinding an assistant conversation requires Claude Code 2.1.322 or later.")
	}

	if o.expectedHistory != "" {
		if cur := f.End().History; cur != o.expectedHistory {
			return nil, rewindError(rewindMismatch, "The conversation changed before rewinding. Reload and try again.")
		}
	}

	plan, err := o.planRewind(f, nil)
	if err != nil {
		return nil, err
	}

	// Stop the process only after all validations passed. It writes until it is stopped, so what is left out is planned again
	// once it is; no message goes in meanwhile, since every send waits for the locks held here.
	var held []agentexec.ProcessInput
	if alive {
		var waiting []agentexec.ProcessInput
		if busy || !d.seat.StopSettled(ctx, d.recoveries, p, d.settle, io.RewindActivity) {
			if !o.stop {
				return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
			}
			if waiting, err = d.stopForRewind(ctx, id, p, io); err != nil {
				return nil, err
			}
		}
		d.rows.SetAssistantTasks(recordwire.AssistantLaunch{ID: wireids.SessionID(id)}, nil)
		shown := plan
		if _, _, err = f.RefreshSpan(); err != nil {
			err = rewindError(rewindFailed, "Could not read the conversation history: %v", err)
		} else {
			plan, err = o.planRewind(f, waiting)
		}
		// One that started after all goes in again too when it is cut: it was waiting when the owner confirmed.
		held = slices.DeleteFunc(waiting, func(w agentexec.ProcessInput) bool {
			return !w.Back && (shown.Removes(string(w.ID)) || err != nil && plan.Removes(string(w.ID)))
		})
		if err != nil {
			d.rows.HoldInputs(id, heldInputs(held))
			go io.SendHeld(context.WithoutCancel(ctx), id)
			return nil, err
		}
	}
	io.ResetRewindContext(id, true)
	shown := f.Shown()
	if d.rows != nil {
		cwd := ""
		if p != nil {
			cwd = p.StartedWith().Cwd
		}
		if cwd == "" {
			cwd = io.RewindDirectory(f)
		}
		d.rows.SaveRewind(id, cwd, plan, heldInputs(held))
		go io.SendHeld(context.WithoutCancel(ctx), id)
	}

	return &ClaudeCut{f, plan, shown, o.reportCut}, nil
}

func (c *ClaudeCut) Apply() (*transcript.File, transcript.Span, bool) {
	f, plan := c.file, c.plan
	from, last, _ := plan.Cut()
	var span transcript.Span
	var ok bool
	if last != "" {
		span, ok = f.RewoundFrom(from, last)
	} else {
		span, ok = f.RewoundAt(plan.TargetUUID())
	}
	if !ok {
		span = f.End()
	}
	return f, span, ok
}

func (c *ClaudeCut) Answer(span transcript.Span, finish func(*transcript.File, []proto.Item)) map[string]any {
	plan := c.plan
	return transcript.CutOf(c.shown, c.file.Shown()).Report(c.report, func(items []proto.Item) { finish(c.file, items) }, map[string]any{
		"prompt":         plan.Prompt(),
		"restore":        RestoreConversation,
		"code_restored":  false,
		"input_cleared":  true,
		"history":        span.History,
		"target_item_id": plan.TargetItemID(),
		"anchor_uuid":    plan.AnchorUUID(),
		"first_message":  plan.FirstMessage(),
		"moved":          plan.Moved(),
	})
}

// planRewind finds where to cut. Rewinding goes by the exact item, whoever wrote it. An edit replaces one of the owner's
// own messages, and a request that names its message by words (an older client) keeps counting only those. waiting: the messages
// that go in again after it, wherever they are by now.
func (o RewindRequest) planRewind(f *transcript.File, waiting []agentexec.ProcessInput) (plan transcript.RewindPlan, err error) {
	if o.reason != proto.RewindReasonEdit && strings.TrimSpace(o.targetItemID) != "" {
		if plan, err = f.PlanRewindPoint(o.targetItemID); err != nil {
			return plan, rewindError(rewindFailed, "Could not read the conversation history: %v", err)
		}
	} else {
		plan = f.PlanRewind(o.targetItemID, o.prompt, o.occurrence, o.promptsAfter)
	}
	again := make([]string, len(waiting))
	for i, w := range waiting {
		again[i] = string(w.ID)
	}
	return plan, plan.Refusal(o.expectedBoundary, o.stop, again)
}

func (o RewindRequest) Preview(f *transcript.File, p *Process, active bool) (assistantwire.RewindPreview, error) {
	plan, err := o.planRewind(f, nil)
	if err != nil {
		return assistantwire.RewindPreview{}, err
	}
	out := plan.Preview()
	if p != nil && p.Alive() {
		out.Working = active || p.Occupied()
		out.Waiting += len(p.HeldInputs())
	}
	return out, nil
}

// RewindPending says the conversation's next message goes on from a rewind.
func RewindPending(rows *record.Store, id string) bool {
	if rows == nil {
		return false
	}
	st, ok := rows.Get(id)
	return ok && (st.PendingRewindReset() || st.PendingRewindAnchor() != "")
}

// rewindTakeBackWait bounds taking the waiting messages back from Claude Code before it is stopped.
const rewindTakeBackWait = 5 * time.Second

// stopForRewind cancels each queued input before stopping the process. A
// timeout puts only this generation back and defers replay until its exit.
func (d Rewinds) stopForRewind(ctx context.Context, id string, p *Process, io ClaudeRewindIO) ([]agentexec.ProcessInput, error) {
	d.recoveries.Cancel(id, p)
	waiting := p.HeldInputs()
	cctx, cancel := context.WithTimeout(ctx, rewindTakeBackWait)
	defer cancel()
	for i := range waiting {
		waiting[i].Back, _ = p.CancelQueued(cctx, string(waiting[i].ID)) // no answer: whether it started is read off the transcript
	}

	o := d.seat.owner
	o.mu.Lock()
	current := o.bySession[id]
	if current != nil && current != p {
		o.mu.Unlock()
		// Never detach a replacement or publish a cut against its history.
		d.rows.HoldInputs(id, heldInputs(slices.DeleteFunc(waiting, func(w agentexec.ProcessInput) bool { return !w.Back })))
		go io.SendHeld(context.WithoutCancel(ctx), id)
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	if current == p {
		p.KeepLaunch(d.seat.policy)
		p.mu.Lock()
		o.takeLocked(p)
		p.mu.Unlock()
	}
	o.mu.Unlock()
	d.seat.Forget(p, false)
	if StopAndWait([]*Process{p}, d.grace, d.kill) > 0 {
		o.StaysAfterRewind(id, p)
		waiting = slices.DeleteFunc(waiting, func(w agentexec.ProcessInput) bool { return !w.Back })
		d.rows.HoldInputs(id, heldInputs(waiting))
		go func() { <-p.Exited(); io.SendHeld(context.WithoutCancel(ctx), id) }()
		return nil, queueRefusal(rewindBusy, "The running turn did not stop in time. Try again.", map[string]any{"reason": "not_stopped"})
	}
	p.ForgetTaskInventory()
	d.seat.on.AssistantLog("assistant %s: stopped its turn to rewind (%d message(s) waited)", id, len(waiting))
	return waiting, nil
}

// heldInputs is what a rewind took back from Claude Code, as the record keeps it until it goes in again.
func heldInputs(back []agentexec.ProcessInput) (held []assistantwire.RewindHeld) {
	for _, w := range back {
		held = append(held, assistantwire.RewindHeld{Text: w.Text, Images: w.Images, Supervision: w.Supervision, SkillOwner: w.SkillOwner, ClientMsgID: w.Turn.ClientMsgID, OnceID: w.Turn.OnceID})
	}
	return held
}

// PrepareClaude resolves a saved rewind before launching the next turn.
// A first-message reset keeps the old transcript available as a branch.
func (d Rewinds) PrepareClaude(ctx context.Context, id string, p *Process, io ClaudeRewindIO, path func(string) string) (anchor string, fresh bool, backup, original string, err error) {
	st, ok := d.rows.Get(id)
	if !ok || !st.PendingRewindReset() && st.PendingRewindAnchor() == "" {
		return
	}
	if p != nil && p.Alive() {
		if !d.seat.StopSettled(ctx, d.recoveries, p, d.settle, io.RewindActivity) {
			err = rewindError(rewindBusy, "Wait for the session to become idle before continuing.")
			return
		}
		d.rows.SetAssistantTasks(recordwire.AssistantLaunch{ID: wireids.SessionID(id)}, nil)
	}
	io.ResetRewindContext(id, true)
	if !st.PendingRewindReset() {
		anchor = st.PendingRewindAnchor()
		return
	}
	fresh, original = true, path(id)
	if original == "" {
		return
	}
	backup = transcript.ResetPath(original)
	if e := os.Rename(original, backup); e != nil {
		if os.IsNotExist(e) {
			backup = ""
		} else {
			err = rewindError(rewindFailed, "Could not reset conversation transcript: %v", e)
		}
	}
	return
}

func RestoreReset(original, backup string) bool {
	return backup != "" && original != "" && os.Rename(backup, original) == nil
}

func ApplyPersistedRewind(rows *record.Store, id string, f *transcript.File) bool {
	if f == nil || id == "" {
		return false
	}
	st, ok := rows.Get(id)
	if !ok || !st.HasRewound() {
		return false
	}
	_, _, _ = f.RefreshSpan()
	return st.RestoreRewound(f)
}

func ClaudeRewindCaps(version string, volatile bool) (bool, bool) {
	supported := termhost.VersionAtLeast(version, W123RoundMinClaude)
	return supported, supported && !volatile
}

// CheckRuntime applies the same rejection order for both runtime routes. A
// connected runtime can load an offline assistant conversation on demand.
func (o RewindRequest) CheckRuntime(s proto.Session, assistant, supported, child, compacting bool) error {
	code := s.Capabilities != nil && s.Capabilities.RewindCode != nil && *s.Capabilities.RewindCode
	if !supported || s.IsSubagent || child || o.restore != RestoreConversation && !code ||
		s.Capabilities != nil && s.Capabilities.Rewind != nil && !*s.Capabilities.Rewind {
		if assistant {
			return rewindError(rewindUnsupported, "This assistant launcher does not support rewinding.")
		}
		return rewindError(rewindUnsupported, "This session does not support the requested rewind.")
	}
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked || !assistant && s.Status == proto.StatusOffline {
		return rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	if compacting {
		return rewindError(rewindBusy, "Wait for compaction to finish before rewinding.")
	}
	return nil
}

// DecorateRewind projects the pending settings and the capabilities of a local assistant row.
func DecorateRewind(sessions *sessionassistant.Sessions, s *proto.Session, st record.View, supported, anyPoint bool) {
	if s.Capabilities == nil {
		s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
	}
	if s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted {
		s.Capabilities.StopCause = st.StopCause()
	}
	s.Capabilities.RewindCode = proto.Bool(false)
	mode, effort, failed := sessions.PendingModes(s.SessionID)
	if mode != "" {
		s.SetPendingPermission(mode, failed)
	}
	if effort != "" {
		s.PendingEffort = &effort
		s.EffortChangeFailed = failed
	}
	if s.IsSubagent || s.Archived {
		supported, anyPoint = false, false
	}
	s.Capabilities.Rewind = proto.Bool(supported)
	s.Capabilities.EditInPlace, s.Capabilities.RewindAnyPoint = supported, anyPoint
}
