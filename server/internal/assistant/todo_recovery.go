package assistant

import (
	"context"
	"fmt"
	"slices"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type todoRecoveryStore interface {
	todoruntime.RecoveryStore
	RecordTodoActiveCheckpoint(context.Context, db.TodoRecoveryState) error
	ResetTodoRecoveryState(context.Context, string, time.Time) error
}

func (s *Service) todoRecoveryStore() todoRecoveryStore {
	st, _ := s.store().(todoRecoveryStore)
	return st
}

// RecordSupervisedTaskActive checkpoints a linked, supervised Agent that is observed working.
func (s *Service) RecordSupervisedTaskActive(ctx context.Context, todoID, machineID, sessionID, boot string) error {
	st := s.todoRecoveryStore()
	if st == nil {
		return nil
	}
	active, err := s.recoveryAgentActive(ctx, todoID, machineID, sessionID)
	if err != nil || !active {
		return err
	}
	return st.RecordTodoActiveCheckpoint(ctx, db.TodoRecoveryState{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, LastActiveBootEpoch: boot,
	})
}

func (s *Service) ResetSupervisedTaskRecovery(ctx context.Context, todoID string) error {
	if st := s.todoRecoveryStore(); st != nil {
		return st.ResetTodoRecoveryState(ctx, todoID, time.Now().UTC())
	}
	return nil
}

// sweepRestartRecovery runs one restart recovery sweep: autoResume is the owner's setting, and sessions reads a
// machine's session list (each machine once for the whole supervision sweep).
func (s *Service) sweepRestartRecovery(ctx context.Context, autoResume bool, now time.Time, sessions func(context.Context, string) ([]proto.Session, error)) error {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	st := s.todoRecoveryStore()
	if st == nil {
		return nil
	}
	policy := todoruntime.ReportToSupervisor()
	if autoResume {
		policy = todoruntime.AutoResume()
	}
	return todoruntime.SweepRecovery(ctx, st, recoveryDelivery{
		s: s, sessions: sessions, devices: s.devices(ctx), asked: s.openAskIDs(ctx),
	}, policy, s.runtimeBootEpoch(), now)
}

type recoveryDelivery struct {
	s        *Service
	sessions func(context.Context, string) ([]proto.Session, error)
	devices  []Device
	asked    map[string]bool
}

func (d recoveryDelivery) RecoveryTarget(ctx context.Context, rec db.TodoRecoveryState) (proto.Session, bool, error) {
	_, ready, err := d.s.recoveryTask(ctx, rec)
	if err != nil || !d.taskReady(rec, ready) {
		return proto.Session{}, false, err
	}
	if !slices.ContainsFunc(d.devices, func(m Device) bool {
		return m.ID == rec.MachineID && (m.Reachable || m.Online)
	}) {
		return proto.Session{}, false, nil
	}
	list, err := d.sessions(ctx, rec.MachineID)
	if err != nil {
		return proto.Session{}, false, nil // this computer has not provided its inventory yet
	}
	for _, c := range list {
		if c.SessionID == rec.SessionID && (c.MachineID == "" || c.MachineID == rec.MachineID) {
			c.MachineID = rec.MachineID
			return c, d.sessionReady(c), nil
		}
	}
	return proto.Session{}, !d.s.sessionUnresolvedApproval(proto.Session{MachineID: rec.MachineID, SessionID: rec.SessionID}), nil
}

// taskReady: ready is the to-do book's answer for rec (its Agent is still the task's active supervised Agent, and its
// supervision waits on nothing); no start of the task's agent may be on its way, and no ask of the owner open.
func (d recoveryDelivery) taskReady(rec db.TodoRecoveryState, ready bool) bool {
	if !ready || d.s.taskStartOnWay(rec.TodoID) {
		return false
	}
	return !d.asked[rec.TodoID]
}

func (d recoveryDelivery) sessionReady(c proto.Session) bool {
	return c.State != proto.StateNeedsYou && !d.s.sessionUnresolvedApproval(c)
}

func (d recoveryDelivery) RecoveryReceipt(ctx context.Context, rec db.TodoRecoveryState) (bool, error) {
	return d.s.todoSessionReceipt(ctx, todoruntime.NewTransport(todoruntime.Worker(), rec.OperationID, rec.MachineID, rec.SessionID))
}

func (d recoveryDelivery) ReportRecovery(ctx context.Context, rec db.TodoRecoveryState) error {
	if err := d.s.reportRecovery(ctx, rec); err != nil {
		return err
	}
	d.s.logf("restart recovery: todo=%s machine=%s session=%s action=reported attempts=%d",
		rec.TodoID, rec.MachineID, rec.SessionID, rec.RecoveryAttempts)
	return nil
}

func (d recoveryDelivery) ResumeRecovery(ctx context.Context, rec db.TodoRecoveryState, session proto.Session, attempt, limit int) (bool, error) {
	origin, ready := d.s.recoveryTaskNow(rec)
	d.asked = d.s.openAskIDs(ctx)
	if !d.taskReady(rec, ready) || !d.sessionReady(session) {
		return false, nil
	}
	prompt := formatRestartAutoResumePrompt(attempt, limit)
	err := d.send(ctx, origin, rec, session, prompt)
	if err == nil {
		d.s.logf("restart recovery: todo=%s machine=%s session=%s action=resumed attempt=%d",
			rec.TodoID, rec.MachineID, rec.SessionID, attempt)
	}
	return err == nil || d.s.recoverySendUnknown(err), err
}

// send delivers prompt to rec's session for the task in conversation origin: a stopped Agent is resumed with it
// (resumeStoppedRecovery), a live one is sent it, and the task's feed shows it as routed.
func (d recoveryDelivery) send(ctx context.Context, origin string, rec db.TodoRecoveryState, session proto.Session, prompt string) error {
	params := sendParams(rec.SessionID, prompt, false)
	params["client_msg_id"] = rec.OperationID
	if stopped, err := d.s.resumeStoppedRecovery(ctx, origin, rec.MachineID, session, params, prompt); stopped {
		return err
	}
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.s.recoverySendWait())
	defer cancel()
	if err := d.s.call(send, rec.MachineID, DeviceSessionSend, params, nil); err != nil {
		return err
	}
	if _, err := d.s.appendFeedOnce(send, rec.OperationID, origin, feedRouted, rec.TodoID, map[string]string{
		"text": prompt, "from": routedFromAssistant, "machine_id": rec.MachineID, "session_id": rec.SessionID,
	}); err != nil {
		d.s.logf("task %s: restart recovery feed: %v", rec.TodoID, err)
	}
	return nil
}

func formatRestartAutoResumePrompt(attempt, maxAttempts int) string {
	return fmt.Sprintf(
		"A Persona manager or computer restart interrupted this supervised task (automatic resume attempt %d/%d). "+
			"Verify the workspace, repository and delivery state before continuing. Clean up only stale artifacts from the interrupted run, "+
			"do not repeat completed work, and do not resend an external action whose outcome is uncertain. "+
			"If the current state cannot be proven, report blocked to the supervisor instead of guessing.",
		attempt, maxAttempts,
	)
}
