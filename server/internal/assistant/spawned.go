package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Failed assistant turns and the conversations conversation_new opens (#4669, docs/assistant/assistant.md "Managing
// its own conversations"). An assistant turn that failed (the node's turn error: is_error, or an answer that is only an
// auth or upstream error) is logged with its conversation and launcher, never its words, which may carry a credential.
// A conversation conversation_new opened is followed until it reports back with conversation_send: a turn of it that
// fails, or one that ends without it ever having reported, leaves one notice in the conversation that opened it
// (OriginRef), under the relay's hop and rate limits as a conversation_send from it would be.

// spawnPinAfterTurn consumes the request once. Waiting for the owner must not block turn-end processing.
func (s *Service) spawnPinAfterTurn(ctx context.Context, machine, sid string) {
	parent, ok := s.relays.PinSpawn(ctx, machine, sid)
	if !ok {
		return
	}

	go func() {
		ctx := context.WithoutCancel(ctx)
		// Build both sides of the approval from the same settings revision. An intervening pin makes the card stale.
		setting := ownSetting{Setting: Setting{Key: "assistant.leaders"}, set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			cfg := s.settings(ctx)
			return s.leadersChange(ctx, cfg, append(slices.Clone(cfg.Leaders), sid))
		}}
		if _, err := s.ownSettingAction(ctx, ToolCall{MachineID: machine, SessionID: parent}, setting, "set", nil); err != nil {
			s.logf("request pin for conversation %s: %v", short(sid), err)
		}
	}()
}

// assistantTurnSettled: a turn of machine's session sid ended and stayed still. For an assistant conversation, a
// failed turn is logged, and a spawned conversation's parent is told when it should be (spawnedTurnSettled).
func (s *Service) assistantTurnSettled(ctx context.Context, machine, sid string) {
	reply := missingReplyOf(s)
	sess, failed, ok := reply.SettledSession(ctx, machine, sid)
	if !ok {
		return
	}
	s.turnResumeComponent().SettleLedger(s.runCtx(), machine, sess)
	s.readiness().RememberMainSuccess(ctx, machine, sess)
	s.spawnedTurnSettled(ctx, sess, failed)
	s.recoverCardWakes(ctx, machine, sess, false)
	reply.RecoverSettled(ctx, machine, sess) // queued relay input takes precedence
	s.drainIfIdle(ctx, machine, sess.SessionID)
	if !failed {
		s.inboxPosts().Every(ctx, machine, sid) // a task set to put every run in the Inbox (inbox_post.go)
	}
}

// spawnedTurnSettled tells the conversation that opened sess (conversation_new) once that sess failed, or that it
// ended a turn without ever reporting back. A turn with more to come (a message queued for it, background work that
// wakes it) is not the end unless it failed. The notice is a message from sess, so it is held to the relay's hop and
// rate limits as sess's own conversation_send would be: past them the parent is not told, and the log says so.
func (s *Service) spawnedTurnSettled(ctx context.Context, sess proto.Session, failed bool) {
	sid := sess.SessionID
	if !failed && (s.relays.QueueCount(sid) > 0 || todoruntime.BackgroundRunning(sess)) {
		return
	}
	parent, ok := s.relays.SettleSpawn(ctx, sid, failed)
	if !ok {
		return
	}
	var adm relay.Admission
	name, err := s.relayFrom(ctx, sid)
	if err == nil {
		here := s.settings(ctx)
		adm, err = s.relays.ReserveSend(relay.Route{MaxHops: autonomy.EffectiveRelayMaxHops(here.Permissions.SavedPolicy(), here.RelayMaxHops)}, sid, parent, time.Now())
	}
	if err != nil {
		s.logf("spawned conversation %s: %s not told: %v", short(sid), short(parent), err)
		return
	}
	n := prompts.SpawnNotice{ID: sid, Title: name, Link: sessionLink(s.webBase(ctx), sess.MachineID, sid, true), Failed: failed}
	if failed {
		n.Error = clip(oneLine(sess.TurnError), 300)
	} else {
		n.Last = clip(oneLine(sess.LastText), 300)
	}
	msg := relay.Message{From: sid, FromTitle: name, Tool: relay.SpawnNoticeTool, Text: prompts.RenderSpawnNotice(n), Hop: adm.Hop, Answer: adm.Answer, At: time.Now().UTC()}
	what := "ended without reporting back"
	if failed {
		msg.State, what = "failed", "failed"
	}
	s.logf("spawned conversation %s %s: telling %s", short(sid), what, short(parent))
	s.relayOrQueue(ctx, parent, msg)
}

// relayOrQueue puts msg into assistant conversation to: now, or queued behind its turn (drainRelays sends it then).
func (s *Service) relayOrQueue(ctx context.Context, to string, msg relay.Message) {
	s.relayOrQueueOn(ctx, s.directionMachine(ctx, s.settings(ctx), to), to, msg)
}

// relayOrQueueOn is relayOrQueue targeting an explicit machine (falling back to directionMachine when empty).
func (s *Service) relayOrQueueOn(ctx context.Context, machine, to string, msg relay.Message) {
	if machine == "" {
		machine = s.directionMachine(ctx, s.settings(ctx), to)
	}
	c, ok := s.session(ctx, machine, to)
	suppress := ok && s.logicalHistory().ConversationExecutionView(machine, to, c, false).SuppressDirectSend()
	if !ok || c.Status == proto.StatusWorking || c.Starting || suppress || s.relays.Waits(to, msg, false) {
		if s.queueRelay(to, msg) > 0 {
			s.publish(ctx) // shown waiting above its composer
			if ok && !suppress {
				if c.Status != proto.StatusWorking && !c.Starting {
					s.drainRelays(machine, []proto.Session{c})
				} else {
					s.drainIfIdle(ctx, machine, to)
				}
			}
		}
		return
	}
	if err := s.tryDirectRelay(ctx, machine, to, &msg); err != nil {
		if s.refusedDirect(ctx, machine, to, msg, err) {
			return
		}
		s.logf("relay %s to %s: %v; queued", msg.Tool, short(to), err)
		if s.queueRelay(to, msg) > 0 {
			s.publish(ctx)
			s.scheduleQueuedRetry(machine, to, err)
		}
	}
}

// taskEndedNotice records another conversation's review in the planning chat without a push or relay hop (#4669).
func (s *Service) taskEndedNotice(ctx context.Context, t todobook.Todo, accepted bool, note string) {
	id, verdict, by := todobook.SupervisorOf(t), todobook.ReviewCancelled, ""
	if t.Origin == "" || id == "" || id == t.Origin || s.isMain(ctx, t.Origin) {
		return
	}
	if accepted {
		verdict = todobook.ReviewAccepted
	}
	if !s.isMain(ctx, id) {
		titles, _ := s.titles.Snapshot()
		if by = oneLine(titles[id].Title()); by == "" {
			by = cmp.Or(s.conversationTitle(ctx, s.directionMachine(ctx, s.settings(ctx), id), id), short(id))
		}
	}
	text := prompts.RenderTaskEnded(prompts.TaskEnded{ID: t.ID, Title: t.Title, Link: todoLink(s.webBase(ctx), t.ID), Verdict: verdict,
		Note: clip(oneLine(note), 200), Supervisor: by, Language: answerLanguage(s.hello(ctx).Locale)})
	s.relayOrQueue(ctx, t.Origin, relay.Message{From: t.ID, FromTitle: "任务「" + t.Title + "」", Tool: relay.TaskEndTool, Text: text, At: time.Now().UTC()}) // i18n-ignore: the queue's label, as the task notices'
}
