package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// The schedule's side of the root package (#23799): what the scheduler reads of the rest of the assistant, as
// methods whose words the schedule can name on its own. Each is a read of a book the root keeps (the fleet's cards,
// the manager's questions, the settings, the pages, the plan tasks' trust, the sends a person made) or a write the root
// does for it (a notice kept for a supervisor, a push recorded in the notification log).

// managerCardsOf is how many cards the fleet holds for machine's session id; only is false when one of them is not a
// managerOwnedQuestion.
func (s *Service) managerCardsOf(machine, id string) (n int, only bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.ix.MachineID != machine || p.ix.SessionID != id {
			continue
		}
		if !managerOwnedQuestion(p.ix) {
			return 0, false
		}
		n++
	}
	return n, true
}

// ownQuestionOut: a card the conversation raised through the manager's own tools (ask_user, a confirmation) is out.
// The snapshot puts it among the fleet's cards a moment later; one listed there already reads busy all the same.
func (s *Service) ownQuestionOut(machine, id string) bool {
	s.questions.mu.Lock()
	defer s.questions.mu.Unlock()
	for _, q := range s.questions.m {
		if q != nil && q.ix.SessionID == id && (q.ix.MachineID == "" || q.ix.MachineID == machine) {
			return true
		}
	}
	return false
}

// waitKey names the wait session is in: the cards it waits on (their ids), else when it entered the state it is in.
// A card answered and a new one raised is another wait.
func (s *Service) waitKey(machine, session string, c proto.Session) string {
	s.fleet.mu.Lock()
	var ids []string
	for id, p := range s.fleet.interactions {
		if p.ix.SessionID == session {
			ids = append(ids, id)
		}
	}
	mk, marked := s.fleet.stateSince[[2]string{machine, session}]
	s.fleet.mu.Unlock()
	if len(ids) > 0 {
		slices.Sort(ids)
		return session + "|" + strings.Join(ids, ",")
	}
	at := c.StateSince
	if marked && !mk.at.IsZero() {
		at = mk.at
	}
	return session + "|" + c.State + "@" + at.UTC().Format(time.RFC3339Nano)
}

// quietTaskTurn: session is a quiet task's own conversation whose turn may go unpushed now
// (assistantwire.QuietTaskFinish): the channels' mirror leaves it out, as the hub's finished push does.
func (s *Service) quietTaskTurn(ctx context.Context, machine, session string) bool {
	if s.meetingTurnNow(machine, session) { // a meeting's batch started it: a side exchange, mirrored nowhere (meeting_turns.go)
		return true
	}
	if end, ok := ctx.Value(supervisionEndKey{}).(supervisionEnd); ok && !end.hold.At.IsZero() {
		sess, ok := s.session(ctx, machine, session)
		return ok && assistantwire.SupervisedFinish(sess, true) && s.endedSupervisionMatches(ctx, session, end)
	}
	sess, ok := s.session(ctx, machine, session)
	if !ok {
		return false
	}
	if s.quietScheduledInput(ctx, machine, sess) {
		return true
	}
	if _, quiet := s.quietRunTurn(ctx, machine, sess); quiet { // nothing to report (schedule_quiet.go)
		return true
	}
	return s.quietTaskOwnFinish(ctx, sess)
}

// knownMain is the main conversation's id, and whether the settings could be read to say: a read that failed is not
// "no main conversation" (savedSettings' zero value is that).
func (s *Service) knownMain(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return s.effective(ctx, v).Main, true
}

func taskStartParams(t Task, text string, ex TaskExecution) startParams {
	return startParams{modelSource: modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}, Text: text, Source: taskMessageSource(t), PermissionMode: t.PermissionMode,
		Purpose: "task." + t.ID, Space: t.Space, Origin: OriginTask, OriginRef: t.ID, MachineID: ex.MachineID, Cwd: ex.Cwd,
		TaskExecution: true, LegacyTaskExecution: ex.LegacyCompatible, PromptSelections: t.PromptSelections,
		TaskModel: &ModelBinding{Provider: models.LauncherProvider(ex.Launcher), Model: ex.Model, Effort: ex.Effort, PermissionMode: ex.PermissionMode}}
}

// grantScheduleKind adds t's kind (trustKey, now that admission fixed the folder that runs) to schedule id's grant.
// Only startPlan's owner Start reaches here. A schedule that is gone or in the health space gets nothing.
func (s *Service) grantScheduleKind(ctx context.Context, id string, t PlanTask) {
	if t.ScheduleBasis == "" {
		return
	}
	s.grantScheduleBasisKind(ctx, id, t.ScheduleBasis, trustKey(t))
}

// scheduleGrantCover is what the grant of t, whose round task_plan is called in, lets start without the card: nil when
// t has no live grant or the round is not clean.
func (s *Service) scheduleGrantCover(ctx context.Context, t Task, machine, session string) func(PlanTask) bool {
	have, ok := s.scheduleGrantKinds(ctx, t, machine, session)
	if !ok {
		return nil
	}
	homes := s.trustHomes(ctx)
	return func(p PlanTask) bool {
		return !p.Readonly && (trustCovers(have, homes, trustKey(p)) || trustCovers(have, homes, trustFolderKey(p)))
	}
}

// startTaskConversation starts task t's run in a new conversation with text, as ex says it runs; newSessionID, when
// set, is the id the conversation is asked to take (a clean round's).
func (s *Service) startTaskConversation(ctx context.Context, t Task, text string, ex TaskExecution, newSessionID string) (proto.Session, error) {
	sp := taskStartParams(t, text, ex)
	sp.NewSessionID = newSessionID
	return s.startConversation(ctx, sp)
}

// hubDeviceCall is call made through the hub.
func (s *Service) hubDeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	return s.hub.DeviceCall(ctx, call)
}

// isStopping: the assistant is shutting down.
func (s *Service) isStopping() bool { return s.stopping.Load() }

// nodeLayer: the assistant reaches the machines through its device layer (s.devs), not only the hub's calls.
func (s *Service) nodeLayer() bool { return s.devs != nil }

// acceptLoaded: the acceptance book has been read.
func (s *Service) acceptLoaded() bool {
	s.accept.mu.Lock()
	defer s.accept.mu.Unlock()
	return s.accept.loaded
}

// fanoutSenderWindow is when sender's fanout wakes went out lately, by target (sendFanout.SenderWindow).
func (s *Service) fanoutSenderWindow(sender string, now time.Time) map[string]time.Time {
	return s.sendFanout.SenderWindow(sender, now)
}

// settingsMachineID is the machine the settings name the assistant's.
func (s *Service) settingsMachineID(ctx context.Context) string { return s.settings(ctx).MachineID }

// defaultPermissionMode is the settings' permission mode for a new run.
func (s *Service) defaultPermissionMode(ctx context.Context) string {
	return s.settings(ctx).DefaultPermissionMode
}

// transientTriageOn: the triage retries a turn that failed for a transient reason.
func (s *Service) transientTriageOn(ctx context.Context) bool {
	return s.triageSwitches(ctx).transientOn()
}

// spaceTracked: space is a space the tracks know.
func (s *Service) spaceTracked(ctx context.Context, space string) bool {
	_, ok := s.spaceTrack(ctx, space)
	return ok
}

// exitRedact: text, leaving the assistant from conversation sid in space, must not show on the lock screen.
func (s *Service) exitRedact(ctx context.Context, text, sid, space string) bool {
	return s.exitPolicy(ctx, text, sid, space).Redact
}

// routinePages is the page store, as the scheduling tool uses it.
func (s *Service) routinePages() (routinePages, bool) {
	st, ok := s.viewsComp().PageStore()
	return st, ok
}

// routinePage is page id, which conversation self on machine may give a routine (WritablePage), the store that holds
// it, and who the page's data grant names for that conversation (views.PageConversationGranter).
func (s *Service) routinePage(ctx context.Context, machine, self, id string) (routinePages, *db.AssistantPageRow, string, error) {
	c, err := s.viewsComp().PageCallerOf(ctx, machine, self, false)
	if err != nil {
		return nil, nil, "", err
	}
	st, _ := s.viewsComp().PageStore()
	p, err := s.viewsComp().WritablePage(ctx, st, c, id)
	return st, p, views.PageConversationGranter(c), err
}

// pageStatusChanged and pageContentChanged tell the apps that page id's routine status or content changed.
func (s *Service) pageStatusChanged(id string)  { s.viewsComp().PageChanged(id, views.PageStatus) }
func (s *Service) pageContentChanged(id string) { s.viewsComp().PageChanged(id, views.PageContent) }

// humanSentHas and humanSentFirst: a person sent this line of session (humanSends.has, humanSends.hasFirst).
func (s *Service) humanSentHas(session, id, text string, picture bool, line string) bool {
	return s.humanSent.has(session, id, text, picture, line)
}

func (s *Service) humanSentFirst(session, text, line string) bool {
	return s.humanSent.hasFirst(session, text, line)
}

// keepNoticeLater keeps a scheduled run's notice, from the card source src under title, for conversation to.
func (s *Service) keepNoticeLater(to, src, title, text string) (int, bool) {
	return s.keepRelayLater(to, relayMsg{
		From:      src,
		FromTitle: title,
		Tool:      src,
		Text:      text,
		At:        time.Now().UTC(),
	})
}

// pushRoutine pushes n, a scheduled task's notice from the card source src, and records it in the notification log
// when the hub took it: the task, its run and the run's status, and its space (spaceKnown: told, not guessed).
func (s *Service) pushRoutine(ctx context.Context, src string, n Notification, taskID, taskTitle, runID string,
	runStatus assistantwire.NotificationRunStatus, space string, spaceKnown bool) error {
	res, err := s.pushResult(withCard(ctx, src), n)
	if err == nil {
		s.recordNotification(ctx, notificationEntry{
			id:         n.ID,
			kind:       assistantwire.NotificationKindRoutinePush,
			source:     src,
			title:      n.Title,
			body:       n.Body,
			machineID:  n.DeviceID,
			sessionID:  n.SessionID,
			taskID:     taskID,
			taskTitle:  taskTitle,
			runID:      runID,
			runStatus:  runStatus,
			space:      space,
			spaceKnown: spaceKnown,
			held:       res.Held,
			heldReason: res.Reason,
		})
	}
	return err
}

// quietRow is the turn row c is at, as a test that a later row of its conversation is still at it (rowAt.holds).
func (s *Service) quietRow(c proto.Session) func(proto.Session) bool { return rowOf(c).holds }

// quietRowAt is the row a quiet run's revision and time name, its words not kept (quietRunBook.restore).
func (s *Service) quietRowAt(rev int64, seen time.Time) func(proto.Session) bool {
	return rowAt{rev: rev, seen: seen}.holds
}

// agentOutside: conversation c is in no category of the live snapshot at now (snapshotAgentGroup).
func (s *Service) agentOutside(c proto.Session, now time.Time) bool {
	return snapshotAgentGroup(c, now) == snapshotAgentOutside
}
