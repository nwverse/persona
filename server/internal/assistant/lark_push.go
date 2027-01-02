package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/feishutier"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Core decides which turns and reminder text can leave. The Lark push port lays out and delivers the copies.
func (s *Service) feishuPush(machine, session, title, body string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = s.feishuPushToldFor(ctx, "", machine, session, title, body, "", nil)
}
func (s *Service) feishuPushToldFor(ctx context.Context, notifID, machine, session, title, body, key string, r *pushgrade.CopyReport) error {
	if _, plugin := s.pluginChannel(ctx, channel.Feishu); plugin {
		if r == nil {
			return meetingbook.ErrFeishuPluginOwned
		}
		r.Going()
		return nil
	}
	if s.larkAbsent() {
		r.Skipped(channel.Feishu)
		return nil
	}
	started := false
	to := assistantwire.SessionRef{MachineID: machine, SessionID: session}
	receipt := assistantwire.LarkPushCopy{
		Started: func() { started = true; r.Going(pushgrade.Copy{Channel: channel.Feishu}) },
		Delivered: func() {
			s.channels().Pushed(channel.Feishu, machine, session)
			s.markNotificationFeishuCopied(notifID)
			r.Went(channel.Feishu, nil)
		},
	}
	err := s.larkModule().PushKeyed(ctx, to, title, body, key, receipt)
	if started {
		r.Went(channel.Feishu, errors.New("nothing was sent")) // ignored if the first card already landed
	} else {
		r.Going() // an on but unready bot has no copy in the report
	}
	return err
}

// larkReminder binds one claimed occurrence to Core's privacy policy and validity check; a generic notice stays for retries.
func (s *Service) larkReminder(ctx context.Context, to assistantwire.SessionRef, todo todobook.Todo, title, body string, private, known bool, space string) assistantwire.LarkReminder {
	var noticeTitle, noticeBody string
	if !private && !known {
		noticeTitle, noticeBody = spaceNotice(s.botLang(ctx))
	}
	private = private || !known
	reminder := assistantwire.LarkReminder{
		Todo: todo.ID,
		Copy: func(ctx context.Context) (string, string, bool) {
			if !private {
				space, known = s.todoSourceSpace(ctx, todo)
				private = !known || s.todoPolicy(ctx, todo).Redacts()
			}
			if !private {
				return title, body, false
			}
			if noticeTitle == "" {
				noticeTitle, noticeBody = s.redactedNotice(ctx, s.botLang(ctx), space)
			}
			return noticeTitle, noticeBody, true
		},
		Delivered: func() { s.channels().Pushed(channel.Feishu, to.MachineID, to.SessionID) },
	}
	if todo.RemindAt != nil {
		at := *todo.RemindAt
		reminder.Schedule = assistantwire.LarkReminderAt(at)
		reminder.Current = func() bool {
			cur, ok := s.book().Now(todo.ID)
			return ok && cur.DoneAt == nil && cur.RemindAt != nil && cur.RemindAt.Equal(at)
		}
	}
	return reminder
}

// feishuMirror selects a turn the Lark module may mirror; Core owns privacy, the push ledger and the briefing claim.
func (s *Service) feishuMirror(ctx context.Context, machine, session string) {
	s.feishuMirrorChecked(ctx, machine, session, false)
}
func (s *Service) feishuMirrorChecked(ctx context.Context, machine, session string, quietCleared bool) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	main := s.isMainOn(ctx, machine, session)
	task, delivery := s.schedule().TaskDeliveryForConversation(ctx, machine, session)
	if task == "" {
		task = s.taskOfConversation(ctx, machine, session)
	}
	scheduledGroup := !main && schedule.IsFeishuDelivery(delivery)
	_, plugin := s.pluginChannel(ctx, channel.Feishu)
	if s.meetingHooks().JustMeNow(machine, session) || plugin && !scheduledGroup {
		return
	}
	layer := s.larkModule()
	f, ready := layer.Features(ctx)
	if !ready {
		return
	}
	// Main and scheduled-task mirrors are gated by the global switches before any session/privacy lookup. Ordinary
	// background turns are probed below for an explicit space-topic binding that itself authorizes delivery.
	if (main || task != "") && !(main && f.Sync || task != "" && (f.Pushes || scheduledGroup)) {
		return
	}
	// Enforce the push: "asked" zero-noise contract here as well as in channelTurnEnded so direct
	// callers still suppress normal finishes of quiet routines without double-querying on the hot path.
	if !quietCleared && s.quietTaskTurn(ctx, machine, session) {
		return
	}
	sess, ok := s.session(ctx, machine, session)
	if !ok || s.trackPolicy(ctx, spaceOf(sess)).Redacts() || s.transientRetryPending(ctx, machine, sess) {
		return
	}
	topicChat, topicThread, spaceTopic := channelpace.SpaceTopicForSession(ctx, layer, machine, session, task, main, sess)
	if sess.WokeByTask && !main && !spaceTopic {
		return // only an exact space-topic binding releases a background-held turn
	}
	if !(main && f.Sync || task != "" && (f.Pushes || scheduledGroup) || spaceTopic) {
		return
	}
	if (spaceTopic || f.Pushes && !scheduledGroup) && s.channels().PushedLately(channel.Feishu, machine, session) {
		return
	}
	asked, answer, turn, ok := channelpace.LastTurnMatching(ctx, channelPorts{s}, machine, session, schedule.DeliveryTurnFilter(delivery))
	if !ok || strings.Contains(asked, "title=\"飞书机器人\"") { // i18n-ignore: matches the stored prompt context tag
		return
	}
	lang := s.botLang(ctx)
	label := ""
	if main {
		label = i18n.T(lang, "assistant-feishu_cards.main_chat")
	}
	if !main && task != "" {
		label = i18n.T(lang, "assistant-feishu_cards.scheduled_task", i18n.Args{"task": task})
		cut := sess.TurnError != "" || schedule.CutOff(answer)
		if s.briefFailure(session, asked, cut) {
			return // the scheduled-run watcher sends the one-per-occurrence facts fallback
		}
		run, receipt, claimed := s.retainedBriefingRunner().ClaimMirror(session, asked, turn, cut)
		if claimed {
			return
		}
		if run != nil {
			s.briefMirror(ctx, machine, session, label, run, receipt, answer, turn, delivery)
			return
		}
	}
	to := s.larkMirror(machine, session, label, main, answer, turn, delivery, spaceTopic)
	if spaceTopic {
		to.ThreadChatID = assistantwire.FeishuChatID(topicChat)
		to.ThreadID = assistantwire.FeishuThreadID(topicThread)
		to.TopicSpace = spaceOf(sess) // retries revalidate this against the live group binding
	}
	mt := assistantwire.LarkMirrorTurn{Asked: asked, Question: channelpace.MirrorQuestion(asked), Answer: answer, Turn: turn}
	// Feishu-PR1: routine task results coalesce; decisions/errors and the kill switch stay on Mirror. An explicit
	// space-topic result is already addressed and must not disappear into the private per-conversation digest.
	if !main && !spaceTopic && !scheduledGroup && s.taskDigestTier(ctx, sess, answer).Coalesce() {
		layer.TaskDigestMirror(ctx, to, mt)
		return
	}
	layer.Mirror(ctx, to, lang, mt)
}
func (s *Service) taskDigestTier(ctx context.Context, sess proto.Session, answer string) feishutier.Decision {
	failed, blocked := donealert.State(sess, replyAsk(sess), turnrecovery.CleanWorkerProcessExit(sess))
	return feishutier.Classify(feishutier.WithEnabled(feishutier.Enabled(ctx, s.store())), feishutier.WithFailed(failed || schedule.CutOff(answer)), feishutier.WithBlocked(blocked), feishutier.WithAwaitingReply(sess.AwaitsReply), feishutier.WithAsk(sess.AwaitsReply))
}

// larkMirror carries the latest-turn and push-ledger checks into a retry without exposing either ledger to the module.
func (s *Service) larkMirror(machine, session, label string, main bool, answer, turn string, delivery *schedule.TaskDelivery, spaceTopics ...bool) assistantwire.LarkMirror {
	group := !main && schedule.IsFeishuDelivery(delivery)
	spaceTopic := len(spaceTopics) > 0 && spaceTopics[0]
	m := channelpace.NewLarkMirror(channelPorts{s}, machine, session, label, main, group, spaceTopic, answer, turn,
		func(ctx context.Context) bool { return s.schedule().MayBeMain(ctx, session) })
	if group {
		m.ThreadChatID = delivery.ChatID
		m.ThreadID = delivery.ThreadID
	}
	return m
}

func (s *Service) feishuAgentDone(machine string, sess proto.Session, head, text, place string, redact bool) {
	session := sess.SessionID
	to := assistantwire.SessionRef{MachineID: machine, SessionID: session}
	s.larkModule().AgentDone(to, func(ctx context.Context) (assistantwire.LarkAgentDone, bool) {
		// The main chat and scheduled tasks already have their own mirrors. A redacted turn stays off Feishu.
		if sess.Assistant || s.mainSessionRep(machine, session) || s.taskSessionRep(machine, session) || redact {
			return assistantwire.LarkAgentDone{}, false
		}
		preferTab := s.useHerdrTabName(ctx)
		label, secondary := feishuSessionNames(sess, preferTab)
		if tab := sess.DisplayTabName(preferTab); tab != "" {
			head = strings.Replace(head, donealert.Title(sess), clip(oneLine(tab), 70), 1)
		}
		failed, blocked := donealert.State(sess, replyAsk(sess), turnrecovery.CleanWorkerProcessExit(sess))
		var storyText, taskLink string
		if task, found := s.taskOf(ctx, s.canonical(machine), session); found {
			story := taskWorkspaceOf(s).TaskStoryNotice(ctx, journeyTodo{t: s.withBrief(task)})
			if story != nil && !s.askPolicyBlocked(ctx, task, &acceptance.Ask{Reason: text, Story: story}) {
				storyText, taskLink = story.Text(s.botLang(ctx)), todoLink(s.webBase(ctx), task.ID)
			}
		}
		return assistantwire.LarkAgentDone{
			Head: s.agentDoneHead(ctx, machine, session, head, failed, blocked), Text: text, Place: place,
			Secondary: secondary, ThreadTitle: label + " · " + s.machineName(machine), StoryText: storyText, TaskLink: taskLink,
			AwaitsReply: sess.AwaitsReply, Failed: failed, Blocked: blocked,
		}, true
	})
}

// agentDoneHead includes the task's direction and title and keeps the status mark at the front.
func (s *Service) agentDoneHead(ctx context.Context, machine, session, head string, failed, blocked bool) string {
	t, ok := s.taskOf(ctx, s.canonical(machine), session)
	if !ok {
		return head
	}
	direction := s.feishuDirection(ctx, t, s.feishuDirections(ctx))
	return donealert.TaskHead(head, t.Title, direction, failed, blocked)
}
