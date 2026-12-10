package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The restart recovery's side of the root package: what it reads of the to-do book, the asks, the starts on their way
// and the supervisor's wakes, and the stopped Agent's resume, each answered in values.

// runtimeBootEpoch is stable for the lifetime of this manager, including in-place restarts.
func (s *Service) runtimeBootEpoch() string {
	if p := s.recoveryBootEpoch.Load(); p != nil {
		return *p
	}
	epoch := "boot_" + randomHex(8)
	s.recoveryBootEpoch.CompareAndSwap(nil, &epoch)
	return *s.recoveryBootEpoch.Load()
}

// supervisedTaskRecoveryEnabled serves the review and completion callers during graduation.
func (*Service) supervisedTaskRecoveryEnabled(context.Context) bool { return true }

// runRestartRecovery is one restart recovery sweep with cfg's policy, reading each machine's session list once into
// lists, which the rest of the supervision sweep reads too.
func (s *Service) runRestartRecovery(ctx context.Context, cfg Settings, now time.Time, lists machineSessions) error {
	return s.sweepRestartRecovery(ctx, cfg.restartAutoResumeOn(), now, func(ctx context.Context, machine string) ([]proto.Session, error) {
		list, read := lists[machine]
		if !read {
			list.list, list.err = s.sessions(ctx, machine)
			lists[machine] = list
		}
		return list.list, list.err
	})
}

// recoveryAgentActive says whether machine/session is to-do todoID's active, linked, supervised Agent (reading the
// to-do book first).
func (s *Service) recoveryAgentActive(ctx context.Context, todoID, machine, session string) (bool, error) {
	t, ok, err := s.todo(ctx, todoID)
	if err != nil || !ok {
		return false, err
	}
	return activeRecoveryAgent(t, machine, session), nil
}

// recoveryTask is rec's task as the restart recovery reads it, after reading the to-do book: its conversation, and
// whether recoveryTaskReady holds.
func (s *Service) recoveryTask(ctx context.Context, rec db.TodoRecoveryState) (string, bool, error) {
	t, ok, err := s.todo(ctx, rec.TodoID)
	if err != nil || !ok {
		return "", false, err
	}
	return t.Origin, recoveryTaskReady(t, rec), nil
}

// recoveryTaskNow is recoveryTask on the to-do book as it is now.
func (s *Service) recoveryTaskNow(rec db.TodoRecoveryState) (string, bool) {
	t, ok := s.todoNow(rec.TodoID)
	if !ok {
		return "", false
	}
	return t.Origin, recoveryTaskReady(t, rec)
}

// recoveryTaskReady: rec's Agent is still t's active supervised Agent, and t's supervision waits on nothing: no review
// state, no wait, no pending plan, no check that needs the owner or is done, no progress reported done.
func recoveryTaskReady(t Todo, rec db.TodoRecoveryState) bool {
	return activeRecoveryAgent(t, rec.MachineID, rec.SessionID) &&
		t.Supervision.state(t) == "" && t.Supervision.Waits == nil && !t.planPending &&
		(t.Check == nil || t.Check.Verdict != verdictNeedsUser && t.Check.Verdict != verdictDone) &&
		(t.Supervision.Progress == nil || t.Supervision.Progress.Kind != "done")
}

// openAskIDs are the to-dos with an open ask of the owner (todoAsks), by id.
func (s *Service) openAskIDs(ctx context.Context) map[string]bool {
	asks := s.todoAsks(ctx)
	ids := make(map[string]bool, len(asks))
	for id := range asks {
		ids[id] = true
	}
	return ids
}

// reportRecovery queues the supervisor's wake for rec's interrupted task.
func (s *Service) reportRecovery(ctx context.Context, rec db.TodoRecoveryState) error {
	return s.enqueueTodoWake(ctx, superviseSignal{
		Todo: rec.TodoID, Kind: sigRecovered, Key: rec.OperationID,
		Machine: rec.MachineID, Session: rec.SessionID, Detail: rec.ReportReason,
	})
}

// resumeStoppedRecovery resumes session on machine with prompt (its send params) when it is a stopped Agent, for the
// task in conversation origin, and says whether it was one: an unreachable computer or a resume that is not allowed is
// not sent.
func (s *Service) resumeStoppedRecovery(ctx context.Context, origin, machine string, session proto.Session, params map[string]any, prompt string) (bool, error) {
	if !stoppedAgent(session) {
		return false, nil
	}
	device, ok := s.device(ctx, machine)
	if !ok || !device.Reachable {
		return true, rpc.NotSent(machineOffline(device.Name))
	}
	const why = "a Persona manager or computer restart interrupted this supervised task"
	if err := s.resumeAllowed(ctx, origin, device, session, why, nil, resumeReview{}); err != nil {
		return true, rpc.NotSent(err)
	}
	_, err := s.resumeAndSend(ctx, origin, device, session, params, why, prompt, "", nil)
	return true, err
}

// recoverySendWait bounds the send to a live Agent (liveSendWait).
func (*Service) recoverySendWait() time.Duration { return liveSendWait }

// recoverySendUnknown says whether a failed send or resume may have reached the Agent (sendUnknown).
func (*Service) recoverySendUnknown(err error) bool { return sendUnknown(err) }

func activeRecoveryAgent(t Todo, machine, session string) bool {
	if t.DoneAt != nil || t.Cancelled() || t.Supervision == nil || t.Supervision.State == reviewAccepted ||
		t.Supervision.State == reviewParked || strings.TrimSpace(t.Origin) == "" {
		return false
	}
	a, linked := findActiveLinkedAgent(t, machine, session)
	return linked && !strings.EqualFold(strings.TrimSpace(a.Source), "manual") &&
		slices.ContainsFunc(t.Supervision.DoneWhen, func(criterion string) bool { return strings.TrimSpace(criterion) != "" })
}

func findActiveLinkedAgent(t Todo, machine, session string) (TodoAgent, bool) {
	for _, a := range t.Agents {
		if a.active() && a.MachineID == machine && a.SessionID == session {
			return a, true
		}
	}
	return TodoAgent{}, false
}
