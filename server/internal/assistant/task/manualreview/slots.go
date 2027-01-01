package manualreview

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type Host struct {
	runner codereview.RunnerHost
	update func(context.Context, string, func(book.Todo) bool, func(*book.Supervision) bool, ...db.TodoSupervisionGuard) (book.Supervision, bool, error)
	link   func(context.Context, string, string, string, string, string, string) error
	signal func(supervisequeue.Signal)
}

func NewHost(update func(context.Context, string, func(book.Todo) bool, func(*book.Supervision) bool, ...db.TodoSupervisionGuard) (book.Supervision, bool, error), link func(context.Context, string, string, string, string, string, string) error, signal func(supervisequeue.Signal), runner codereview.RunnerHost) Host {
	return Host{runner: runner, update: update, link: link, signal: signal}
}

type Ref struct{ parent, id, machine, session string }

func NewRef(parent, id string) Ref { return Ref{parent: parent, id: id} }
func (r Ref) WithSession(machine, session string) Ref {
	r.machine, r.session = machine, session
	return r
}

func Find(rows map[string]book.Todo, machine, session string) (Ref, bool) {
	for _, t := range rows {
		for _, a := range t.Agents {
			id, ok := strings.CutPrefix(a.Via, book.ManualVia)
			if ok && id != "" && a.Source == book.SourceReview && a.SessionID == session && a.MachineID == machine && a.ReleasedAt != nil {
				return Ref{t.ID, id, machine, session}, true
			}
		}
	}
	return Ref{}, false
}

func Validate(t book.Todo) error {
	if t.DoneAt != nil || t.Cancelled() {
		return db.ErrTodoCompleted
	}
	return t.Supervision.CanReview()
}

func (h Host) Reserve(ctx context.Context, ref Ref, now time.Time) error {
	var why error
	_, ok, err := h.update(ctx, ref.parent, func(t book.Todo) bool {
		why = Validate(t)
		return why == nil
	}, func(v *book.Supervision) bool {
		v.ReviewSlots = append(v.ReviewSlots, book.ManualReviewSlot{ID: ref.id, State: "running", StartedAt: now})
		return true
	})
	if !ok {
		return cmp.Or(err, why, db.ErrTodoSupervisionChanged)
	}
	return err
}

func (h Host) Bind(ctx context.Context, ref Ref, cwd, agent string) error {
	if ref.session == "" || ref.machine == "" {
		return errors.New("reviewer did not start")
	}
	var conflict error
	_, ok, err := h.update(ctx, ref.parent, func(t book.Todo) bool {
		for _, a := range t.Agents {
			if a.SessionID == ref.session {
				conflict = errExistingSession
				return false
			}
		}
		return t.DoneAt == nil
	}, func(v *book.Supervision) bool {
		slot := v.RunningReview(ref.id)
		if slot == nil || slot.SessionID != "" {
			return false
		}
		slot.MachineID, slot.SessionID = ref.machine, ref.session
		return true
	})
	if err != nil || !ok {
		return cmp.Or(conflict, err, errors.New("review requires a new independent session on an open task"))
	}
	return h.link(ctx, ref.parent, ref.machine, ref.session, cwd, agent, book.ManualVia+ref.id)
}

func (h Host) Record(ctx context.Context, ref Ref, kind, text string, evidence []string, now time.Time, failed bool) error {
	if runes := []rune(text); len(runes) > 4000 {
		text = string(runes[:4000])
	}
	_, changed, err := h.update(ctx, ref.parent, func(t book.Todo) bool { return t.DoneAt == nil }, func(v *book.Supervision) bool {
		slot := v.RunningReview(ref.id)
		if slot == nil || !failed && (ref.session == "" || slot.MachineID != ref.machine || slot.SessionID != ref.session) {
			return false
		}
		switch {
		case failed:
			slot.State, slot.EndedAt, slot.Report = "failed", now, text
		case kind == supervisequeue.UpReportDone:
			slot.Finish(text, now)
		default:
			slot.Report = text
		}
		return true
	})
	if err == nil && changed {
		h.signal(supervisequeue.Signal{Todo: ref.parent, Kind: supervisequeue.SigReport, Key: book.ManualVia + ref.id + ":" + now.Format(time.RFC3339Nano), At: now, LatestReportAt: now, Machine: ref.machine, Session: ref.session, Report: kind, Detail: "Independent review: " + text, Evidence: evidence})
		if failed && ref.session != "" {
			return cleanup(ctx, h.runner, ref)
		}
	}
	return err
}

func (h Host) Report(ctx context.Context, ref Ref, a assistantwire.WorkerReportArgs, now time.Time) (string, error) {
	if a.ReportTask != "" && a.ReportTask != ref.parent {
		return "", errors.New("review report task does not match parent")
	}
	text, err := assistantwire.AdmitReportEnvelope(&a)
	if err != nil {
		return "", err
	}
	if err = h.Record(ctx, ref, string(a.Kind), text, a.Evidence, now, false); err != nil {
		return "", err
	}
	return "Review received on the original task", nil
}

func LaunchParams(params map[string]any, r assistantwire.ResolvedLaunchWire, entry prompts.TaskHandoff, language, title, prompt, extra, cwd, inputID string, criteria []string, boundary *proto.BoundaryConstraints) error {
	if r.Capability != "readonly" {
		return errors.New("review requires read-only capability")
	}
	entry.Readonly, entry.Language = true, language
	parts := []string{prompt, extra}
	if len(criteria) > 0 {
		parts = append(parts, prompts.RenderSlimTaskDoneWhen(criteria, language))
	}
	if entry.VerifiedEntry() {
		parts = append(parts, prompts.RenderTaskHandoff(entry))
	}
	params["prompt"] = prompts.WithReadonlyTaskConstraint(strings.Join(parts, "\n\n"), language, true)
	params["cwd"], params["tab_name"] = cwd, title
	delete(params, "enforce_readonly")
	params["client_msg_id"] = inputID
	if boundary != nil {
		params[proto.ParamBoundaryConstraints] = boundary.Clone()
	}
	return nil
}

// Start reserves before any launch I/O and releases a failed reservation
// even if the original tool call was cancelled.
func (host Host) Start(ctx context.Context, ref Ref, timeout, saveTimeout time.Duration, launch func(context.Context, string) error) (err error) {
	if err = host.Reserve(ctx, ref, time.Now().UTC()); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			save, stop := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
			defer stop()
			if e := host.Record(save, ref, supervisequeue.UpReportBlocked, "Reviewer could not start", nil, time.Now().UTC(), true); e != nil {
				err = errors.Join(err, e)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return launch(ctx, ref.id)
}

// A short outage must not release a reviewer while the node reconnects.
// The absolute budget remains in force through restarts and permission waits.
const offlineGrace = 90 * time.Second

func (h Host) Reconcile(ctx context.Context, t book.Todo, now time.Time, startWait, maxDuration time.Duration, session func(context.Context, string, string) (proto.Session, bool), ended func(context.Context, string, string)) error {
	if t.DoneAt != nil || !t.Supervision.HasRunningReview() {
		return nil
	}
	slot := t.Supervision.ReviewSlots[len(t.Supervision.ReviewSlots)-1]
	ref := NewRef(t.ID, slot.ID).WithSession(slot.MachineID, slot.SessionID)
	age := now.Sub(slot.StartedAt)
	if maxDuration <= 0 {
		maxDuration = codereview.DefaultMaxDuration
	}
	fail := func(reason string) error {
		return h.Record(ctx, ref, supervisequeue.UpReportBlocked, reason, nil, now, true)
	}
	if found, ok := Find(map[string]book.Todo{t.ID: t}, slot.MachineID, slot.SessionID); !ok || found != ref {
		if age >= min(startWait, maxDuration) {
			// Without a matching reviewer link the session is not ours to stop.
			return h.Record(ctx, NewRef(t.ID, slot.ID), supervisequeue.UpReportBlocked, "Review start was interrupted", nil, now, true)
		}
		return nil
	}
	row, ok := session(ctx, ref.machine, ref.session)
	if ok && row.Status == proto.StatusInterrupted {
		return fail("The review was interrupted")
	}
	if age >= maxDuration {
		return fail("The review exceeded its time limit")
	}
	if !ok {
		if age >= offlineGrace {
			return fail("The reviewer session is missing")
		}
		return nil
	}
	offline := row.Status == proto.StatusOffline || row.State == proto.StateOffline
	if offline && !slot.OfflineSince.IsZero() && now.Sub(slot.OfflineSince) >= offlineGrace {
		return fail("The reviewer stayed offline")
	}
	if offline == slot.OfflineSince.IsZero() {
		_, _, err := h.update(ctx, t.ID, func(t book.Todo) bool { return t.DoneAt == nil }, func(v *book.Supervision) bool {
			current := v.RunningReview(slot.ID)
			if current == nil || current.OfflineSince != slot.OfflineSince {
				return false
			}
			current.OfflineSince = time.Time{}
			if offline {
				current.OfflineSince = now
			}
			return true
		})
		if err != nil {
			return err
		}
	}
	if offline || row.Starting || row.BackgroundWorking || row.Status == proto.StatusWorking || row.State == proto.StateWorking {
		return nil
	}
	if row.Status == proto.StatusDone || (row.State == proto.StateIdle || row.State == proto.StateUnread) && row.UpdatedAt.After(slot.StartedAt) {
		ended(ctx, ref.machine, ref.session)
	}
	return nil
}
