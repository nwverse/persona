package lark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

type renderedReply struct {
	Audience string         `json:"audience"`
	Card     map[string]any `json:"card"`
	actions  []string
}

func parseRenderedReply(answer string, run *channel.Run) (*renderedReply, bool) {
	raw, marked := strings.CutPrefix(strings.TrimSpace(answer), "persona-card-v1 ")
	if !marked || strings.ContainsAny(raw, "\r\n") {
		return nil, false
	}
	var reply renderedReply
	if len(raw) > 64<<10 || json.Unmarshal([]byte(raw), &reply) != nil || reply.Card["schema"] != "2.0" ||
		run.ReplyTo == "" || run.SessionID == "" || readRun(run.Ext) {
		return nil, true
	}
	body, _ := reply.Card["body"].(map[string]any)
	elements, _ := body["elements"].([]any)
	audience := "dm"
	if run.Ext["chat"] != "" || run.Ext["thread"] != "" {
		if run.Ext["chat"] == "" || run.Ext["thread"] == "" {
			return nil, true
		}
		audience = "topic"
	}
	if len(elements) == 0 || reply.Audience != audience || !reply.prepare(reply.Card, 0) {
		return nil, true
	}
	return &reply, true
}

func replyActionKey(value map[string]any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func (reply *renderedReply) prepare(node any, depth int) bool {
	if depth > 48 {
		return false
	}
	switch part := node.(type) {
	case []any:
		for _, child := range part {
			if !reply.prepare(child, depth+1) {
				return false
			}
		}
	case map[string]any:
		if _, reserved := part["a"]; reserved || part["name"] == "a" {
			return false
		}
		for _, child := range part {
			if !reply.prepare(child, depth+1) {
				return false
			}
		}
		if part["type"] == "callback" {
			value, _ := part["value"].(map[string]any)
			if len(value) == 0 || len(reply.actions) >= 32 {
				return false
			}
			reply.actions = append(reply.actions, replyActionKey(value))
			part["value"] = map[string]any{"a": "card_reply", "data": value}
		}
	}
	return true
}

func (sink feishuSink) postRenderedReply(ctx context.Context, run *channel.Run, reply *renderedReply, delivery *assistantwire.FeishuAnswerDelivery) error {
	service := sink.s
	target := runTo(run.Ext)
	target.NoDetour = true
	content, err := json.Marshal(reply.Card)
	if err != nil {
		return err
	}
	progress := run.Ext["card"]
	message, err := service.botPostContent(ctx, target, run.ReplyTo, string(content), "", answerKey(run.ID, progress))
	if err == nil && message == "" {
		err = errors.New("missing card receipt")
	}
	delivery.AllRefused = err != nil && service.h.AnswerDefinitelyRejected(err)
	if err != nil && service.unreachable(err) {
		return err
	}
	if err == nil {
		service.bindRenderedReply(ctx, run, message, reply.actions)
		delivery.Complete = true
	}
	lang := service.botLang(ctx)
	if progress != "" {
		closeout := service.foldedProgressCard(lang, nil)
		if err != nil {
			closeout = botcard.NewCard("", "", "").Note(i18n.T(lang, "hub-bots_chat.card_refused"))
		}
		if updateErr := service.botUpdateAnswerCard(ctx, progress, closeout); updateErr != nil {
			service.logf("bots: close rendered reply progress: %v", updateErr)
		}
	}
	if err != nil {
		return err
	}
	sink.finishReactions(ctx, run, true, channel.EndDone, false)
	return nil
}

func (service core) bindRenderedReply(ctx context.Context, run *channel.Run, message string, actions []string) {
	book := service.fbot()
	book.mu.Lock()
	defer book.mu.Unlock()
	service.loadBotLocked(ctx)
	if !book.loaded || book.st.Threads[message] != nil {
		return
	}
	book.st.Threads[message] = &botThread{Target: botTargetOf(run), Title: run.Label, At: book.clock().UTC(),
		ReplyActions: actions, ReplyChat: run.Ext["chat"], ReplyThread: run.Ext["thread"]}
	service.saveBotStateLocked()
}

func (service core) renderedReplyAction(ctx context.Context, press *botcard.CardAction) *botcard.CardResponse {
	message := press.Context.MessageID
	lang := service.botLang(ctx)
	value, _ := press.Action.Value["data"].(map[string]any)
	if message == "" || len(value) == 0 || press.Action.Value["a"] != "card_reply" {
		return toast("error", i18n.T(lang, "assistant-feishu_cards.card_expired"))
	}
	return service.runCardToastAction(ctx, "reply:"+message, press.Context.ChatID, message, time.Minute, false,
		func(work context.Context) (string, string) {
			status, err := service.feishuStatus(work)
			if err != nil || !status.Ready || status.Owner == "" || status.Owner != press.Operator.OpenID {
				return "error", i18n.T(lang, "http-status.unavailable")
			}
			if !service.resumeRenderedReply(work, status, press, value) {
				return "error", i18n.T(lang, "assistant-feishu_cards.card_expired")
			}
			return "success", i18n.T(lang, "assistant-feishu_cards.working_on_it")
		})
}

func (service core) resumeRenderedReply(ctx context.Context, status FeishuStatus, press *botcard.CardAction, value map[string]any) bool {
	message := press.Context.MessageID
	book := service.fbot()
	book.mu.Lock()
	binding := book.st.Threads[message]
	valid := binding != nil && book.clock().Sub(binding.At) <= botThreadsKeepFor &&
		slices.Contains(binding.ReplyActions, replyActionKey(value)) && slices.Contains(status.Chats, press.Context.ChatID) &&
		(binding.ReplyChat == press.Context.ChatID || binding.ReplyChat == "" && status.Chats[0] == press.Context.ChatID)
	if !valid {
		book.mu.Unlock()
		return false
	}
	claimed := binding.ReplyActions
	binding.ReplyActions = nil
	book.mu.Unlock()

	started := service.startRenderedReply(ctx, status, press, value, binding)
	book.mu.Lock()
	defer book.mu.Unlock()
	if book.st.Threads[message] == binding {
		if started {
			service.saveBotStateLocked()
		} else {
			binding.ReplyActions = claimed
		}
	}
	return started
}

func (service core) startRenderedReply(ctx context.Context, status FeishuStatus, press *botcard.CardAction, value map[string]any, binding *botThread) bool {
	if service.botAllowed(service.botLang(ctx), status.Features, binding.Target) != nil {
		return false
	}
	resolved, err := service.resolveBotTarget(ctx, binding.Target)
	if err != nil || resolved.IsNew || resolved.Session.SessionID != binding.Target.SessionID || resolved.Machine != binding.Target.MachineID {
		return false
	}
	data, err := json.Marshal(map[string]any{"event": "card_reply", "value": value, "form_value": press.Action.FormValue})
	if err != nil || len(data) > 16<<10 {
		return false
	}
	ext := map[string]string{"chat": binding.ReplyChat, "thread": binding.ReplyThread}
	return service.h.StartRun(ctx, resolved, binding.Target, press.Context.MessageID, string(data), nil, "", "", ext) == nil
}
