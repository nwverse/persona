package lark

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s core) botModels(ctx context.Context, f FeishuFeatures, messageID, cmd, model, root, parent string) {
	l := s.botLang(ctx)
	note := func(key string, args ...i18n.Args) {
		s.botNote(ctx, messageID, i18n.T(l, "assistant-feishu_cards."+key, args...))
	}
	if !f.Main {
		note("main_off")
		return
	}
	t := s.botTargetFor(root, parent)
	if t.Kind != targetMain && t.Kind != targetPersona {
		note("model_unavailable")
		return
	}
	rt, err := s.h.ResolveTarget(ctx, t)
	if err != nil {
		note("model_unavailable")
		return
	}
	if rt.IsNew {
		note("model_new")
		return
	}
	t.MachineID, t.SessionID = rt.Machine, rt.Session.SessionID
	if cmd == "/modelchange" && model == "" {
		note("model_change_usage")
		return
	}
	ctx = i18n.With(ctx, l)
	cat, err := s.h.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{IncludeListed: true, Target: t, Lang: string(l), Candidate: model})
	if err != nil {
		note("model_error", i18n.Args{"error": i18n.Localize(err, l)})
		return
	}
	if cmd == "/modelchange" {
		if !cat.CandidateListed {
			note("model_change_unknown", i18n.Args{"model": model})
			return
		}
		result, err := s.h.SwitchSessionModel(ctx, assistantwire.ChatModelSwitchReq{Target: t, MessageID: assistantwire.ChatMessageID(messageID), ListedLauncher: cat.Launcher, Patch: assistantwire.ChatModelPatch{Model: model}})
		if err != nil {
			note("model_error", i18n.Args{"error": i18n.Localize(err, l)})
			return
		}
		switch result.Outcome {
		case assistantwire.ChatSwitched:
			note("model_change_done", i18n.Args{"model": model})
		case assistantwire.ChatQueued:
			note("model_queued")
		case assistantwire.ChatSwitching:
			note("model_switching")
		default:
			key := result.ReasonKey
			if key == "" {
				key = "assistant-feishu_cards.model_refused"
			}
			text := i18n.T(l, key)
			for _, alt := range result.Alternatives {
				text += "\n• " + strings.TrimSpace(alt.Runtime+" "+alt.Model+" "+alt.Effort)
			}
			s.botNote(ctx, messageID, text)
		}
		return
	}
	launcher, current, res := cat.Launcher, cat.Current.Model, cat.Listed
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-feishu_cards.model_list_title"))
	fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_launcher", i18n.Args{"launcher": launcher}))
	if current != "" {
		fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_current", i18n.Args{"model": current}))
	}
	if len(res.Models) == 0 {
		fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_empty"))
	} else {
		for _, m := range res.Models {
			if m.ID == "" {
				continue
			}
			line := "\n• " + m.ID
			if b.Len()+len(line) > 16000 {
				fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_truncated"))
				break
			}
			b.WriteString(line)
		}
	}
	fmt.Fprintf(&b, "\n%s", i18n.T(l, "assistant-feishu_cards.model_list_hint"))
	s.botNote(ctx, messageID, b.String())
}

// handleModel consumes only explicit commands and exact catalog aliases. Keep the
// resolved session pinned between the switch and delivery, including for main.
func (s core) handleModel(ctx context.Context, ev botcard.MessageEvent, content botcard.Content, t botTarget, topic *feishuTopic, f FeishuFeatures) bool {
	words := content.Text
	if topic != nil {
		words = openingCommandWords(ev, content)
	}
	if ev.Message.MessageType == "post" && len(content.Media) > 0 {
		// Inline images can touch the preceding command without a space.
		words = strings.ReplaceAll(words, "[图片]", " [图片]") // i18n-ignore: botcard media marker
	}
	word, _, ok := parseBotCommand(words)
	if !ok {
		return false
	}
	verb := modelWord(word)
	if reservedModelWord(verb) {
		return false
	}
	l := s.botLang(ctx)
	id := ev.Message.MessageID
	note := func(text string) {
		if t.Kind == targetMain && topic != nil {
			text = i18n.T(l, "assistant-feishu.main_chat") + "\n" + text
		}
		s.botNoteTo(ctx, topic.target(), id, text)
	}
	explicit := modelVerb(verb)
	if t.Agent() {
		if word == "/rt" && topic == nil {
			note(i18n.T(l, "assistant-feishu_cards.model_unavailable"))
			return true
		}
		return false
	}
	if err := s.botAllowed(l, f, t); err != nil {
		if explicit {
			note(err.Error())
		}
		return explicit
	}
	ctx = i18n.With(ctx, l)
	rt, err := s.resolveBotTarget(ctx, t)
	var cat assistantwire.ChatModelCatalog
	if err == nil {
		t.MachineID, t.SessionID = rt.Machine, rt.Session.SessionID
		cat, err = s.h.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{Target: t, Lang: string(l), IncludeListed: false})
	}
	if err != nil {
		if explicit {
			note(i18n.T(l, "assistant-feishu_cards.model_unavailable"))
		}
		return explicit
	}
	c, matched := modelCommandFor(words, cat)
	if !matched {
		return false
	}
	payload := c.body != "" || len(content.Media) > 0
	switch {
	case c.problem != "":
		note(i18n.T(l, c.problem))
		return true
	case c.query:
		if payload {
			note(i18n.T(l, "assistant-feishu_cards.model_invalid"))
		} else {
			note(renderModelCatalog(l, cat))
		}
		return true
	}
	var start *proto.ExecutionSpec
	if !c.literal {
		if rt.IsNew {
			if !payload {
				note(i18n.T(l, "assistant-feishu_cards.model_first"))
				return true
			}
			if !c.reset {
				start = &c.patch
			}
		} else {
			res, err := s.h.SwitchSessionModel(ctx, assistantwire.ChatModelSwitchReq{Target: t, MessageID: assistantwire.ChatMessageID(id), Reset: c.reset, Patch: assistantwire.ChatModelPatch(c.patch)})
			if err != nil {
				res = assistantwire.ChatModelSwitchResult{ReasonKey: modelErrorKey(err)}
			}
			reply := modelReceipt(l, res)
			allowed := res.Outcome == assistantwire.ChatSwitched || res.Outcome == assistantwire.ChatSwitching
			if payload && !allowed {
				reply += "\n" + i18n.T(l, "assistant-feishu_cards.model_unsent")
			}
			note(reply)
			if !allowed || !payload {
				return true
			}
		}
	}
	content.Text = c.body
	if err := s.sendResolved(ctx, &ev, content, t, topic, rt, start); err != nil {
		text := i18n.T(l, "assistant-feishu_cards.model_unsent")
		if start != nil {
			text = i18n.T(l, modelErrorKey(err)) + "\n" + text
		}
		note(text)
	}
	return true
}

func modelErrorKey(err error) string {
	var m *i18n.Message
	if errors.As(err, &m) && strings.HasPrefix(m.Key, "assistant-feishu_cards.model_") {
		return m.Key
	}
	return "assistant-feishu_cards.model_refused"
}

func modelSpecText(s proto.ExecutionSpec) string {
	part := func(v string) string {
		if v == "" {
			return "–"
		}
		return v
	}
	return strings.Join([]string{part(s.Runtime), channelSelector(s.Channel), part(s.Model), part(s.Effort)}, " · ")
}

func modelReceipt(l i18n.Lang, r assistantwire.ChatModelSwitchResult) string {
	switch r.Outcome {
	case assistantwire.ChatSwitched:
		return i18n.T(l, "assistant-feishu_cards.model_applied")
	case assistantwire.ChatSwitching:
		return i18n.T(l, "assistant-feishu_cards.model_switching")
	case assistantwire.ChatQueued:
		return i18n.T(l, "assistant-feishu_cards.model_queued")
	}
	key := r.ReasonKey
	if !strings.HasPrefix(key, "assistant-feishu_cards.model_") {
		key = "assistant-feishu_cards.model_refused"
	}
	return i18n.T(l, key) + modelAlternatives(r.Alternatives)
}

func modelAlternatives(alts []proto.ExecutionSpec) string {
	var out string
	for _, a := range alts[:min(3, len(alts))] {
		out += "\n→ " + modelSpecText(a)
	}
	return out
}

func renderModelCatalog(l i18n.Lang, cat assistantwire.ChatModelCatalog) string {
	state := i18n.T(l, "assistant-feishu_cards.model_fixed")
	if cat.Default {
		state = i18n.T(l, "assistant-feishu_cards.model_default")
	}
	if cat.Running {
		state += " · " + i18n.T(l, "assistant-feishu_cards.model_running")
	}
	if cat.Switching {
		state += " · " + i18n.T(l, "assistant-feishu_cards.model_switching")
	}
	var names []string
	for _, a := range cat.Aliases {
		word := "/" + a.Name
		if !reservedModelWord(word) && !modelVerb(word) && !slices.Contains(names, word) {
			names = append(names, word)
		}
	}
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-feishu_cards.model_summary", i18n.Args{"state": state, "current": modelSpecText(cat.Current), "efforts": strings.Join(cat.Efforts, " / "), "aliases": strings.Join(names, " ")}))
	for _, blocked := range []bool{false, true} {
		for _, v := range cat.Choices {
			if (v.Level == proto.CombinationBlocked) != blocked {
				continue
			}
			line := "\n• " + modelSpecText(v.Spec)
			if blocked {
				line += " · " + i18n.T(l, "assistant-feishu_cards.model_blocked") + modelAlternatives(v.Alternatives)
			}
			if b.Len()+len(line) > 16000 {
				return b.String() + "\n" + i18n.T(l, "assistant-feishu_cards.model_list_truncated")
			}
			b.WriteString(line)
		}
	}
	return b.String()
}
