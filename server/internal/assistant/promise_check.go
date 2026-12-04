package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Narrow authored follow-up only: questions, examples and conditional offers are not promises.
var promisePattern = lazyre.New(`(?i)^(?:我会(?:跟进|继续跟进|盯|安排|处理)|我来(?:跟进|盯|安排|处理)|下一步我(?:去|会)|之后我会|i(?: will|'ll|’ll) (?:follow up|keep (?:watching|tracking)|monitor|take care of|schedule|create a (?:task|to-do)|implement)\b)[^。！？.!?\n]*`) // i18n-ignore: matching source prose

// Time-prefixed owner updates and concrete later arrangements also commit to future work.
var deferredPromisePattern = lazyre.New(`^(?:白天|明早|之后)[，, ]*(?:(?:我把|我来)[^。！？.!?\n]{0,120}(?:发给你|告诉你)[^。！？.!?\n]*|(?:我)?再安排[^。！？.!?\n]{1,120})`) // i18n-ignore: matching source prose

// A specific day/deadline plus a review verb is narrower than an open-ended promise to report results.
var timedReviewPromisePattern = lazyre.New(`^(?:最晚)?(?:明天(?:早上|上午|中午|下午|晚上)?(?:[0-9零一二三四五六七八九十两]{1,3}点(?:半)?)?|今天(?:早上|上午|中午|下午|晚上)?[0-9零一二三四五六七八九十两]{1,3}点(?:半)?)[，, ]*我(?:会|再)(?:复查|查一次|看一下)[^。！？.!?\n]*`) // i18n-ignore: matching source prose

func untrackedPromises(reply string) []string {
	var found []string
	fence := false
	for _, raw := range strings.Split(reply, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = !fence
			continue
		}
		if fence || strings.HasPrefix(line, ">") || strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
			continue
		}
		line = promiseUnquoted(line)
		for _, sentence := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune("。！!", r) }) { // i18n-ignore: sentence punctuation in source prose
			sentence = strings.TrimSpace(sentence)
			lower := strings.ToLower(sentence)
			conditional := false
			for _, word := range []string{"如果", "前提", "若", " if ", " unless ", " provided "} { // i18n-ignore: conditional source prose
				conditional = conditional || strings.Contains(lower, word)
			}
			if conditional {
				continue
			}
			if strings.ContainsAny(sentence, "?？") { // i18n-ignore: question punctuation in source prose
				continue
			}
			match := promisePattern.FindString(sentence)
			if match == "" {
				match = deferredPromisePattern.FindString(sentence)
				// A time of day can also describe a completed action or a refusal.
				for _, word := range []string{"不会发给你", "不发给你", "未发给你", "不会告诉你", "不告诉你", "未告诉你", "发给你了", "告诉你了", "安排好了"} { // i18n-ignore: source prose indicating no future commitment
					if strings.Contains(sentence, word) {
						match = ""
						break
					}
				}
			}
			if match == "" {
				match = timedReviewPromisePattern.FindString(sentence)
			}
			if match != "" {
				key := strings.ToLower(strings.Join(strings.Fields(match), " "))
				if !slices.Contains(found, key) {
					found = append(found, key)
				}
			}
		}
	}
	return found
}

func promiseActionInTurn(items []proto.Item) bool {
	calls := map[string]bool{}
	for _, it := range items {
		name := it.ToolName
		if i := strings.LastIndex(name, "__"); i >= 0 {
			name = name[i+2:]
		}
		switch name {
		case "todo_create", "todo_update", "task_plan", "schedule_followup", "task_spawn", "agent_start", "ask_user":
			if it.ToolUseID != "" {
				calls[it.ToolUseID] = true
			}
		case "task_review":
			var a struct {
				Verdict string `json:"verdict"`
				Until   string `json:"until"`
			}
			if json.Unmarshal(it.ToolInput, &a) == nil && a.Verdict == reviewParked && strings.TrimSpace(a.Until) != "" && it.ToolUseID != "" {
				calls[it.ToolUseID] = true
			}
		case "agent_send":
			var a struct {
				Task json.RawMessage `json:"task"`
			}
			if json.Unmarshal(it.ToolInput, &a) == nil && givenTask(a.Task) != nil && it.ToolUseID != "" {
				calls[it.ToolUseID] = true
			}
		}
		if it.Kind == "tool_result" && !it.IsError && calls[it.ToolUseID] {
			return true
		}
	}
	return false
}

func (s *Service) promiseCheckEnabled(ctx context.Context) bool {
	v := s.settings(ctx).PromiseCheck
	return v == nil || *v
}

func (s *Service) setPromiseCheck(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, raw, s.promiseCheckEnabled, "assistant.promise_check is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-promise_check.setting", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PromiseCheck }, "assistant.promise_check = %t")
}

// This advisory runs after delivery. Durable relay admission keeps normal reply and user-presence handling intact.
func (s *Service) promiseCheckSettled(ctx context.Context, machine, sid string) {
	cfg := s.settings(ctx)
	leader := s.directionOf(sid)
	if !s.promiseCheckEnabled(ctx) || !(isMainSession(cfg, machine, sid) || slices.Contains(cfg.Leaders, sid) && leader != nil && leader.Outside == nil && s.sameMachine(machine, s.directionMachine(ctx, cfg, sid))) {
		return
	}
	c, ok := s.session(ctx, machine, sid)
	if !ok || !c.Assistant || c.Archived || c.Starting || c.TurnError != "" || c.Status != proto.StatusDone && c.Status != proto.StatusIdle {
		return
	}
	_, reply, items, err := s.lastTurnRead(ctx, machine, sid)
	if err != nil || promiseActionInTurn(items) {
		return
	}
	promises := untrackedPromises(reply)
	if len(promises) == 0 || s.store() == nil {
		return
	}
	s.promiseCheckMu.Lock()
	defer s.promiseCheckMu.Unlock()
	now, ok := s.session(ctx, machine, sid)
	if !ok || now.Starting || now.Status != proto.StatusDone && now.Status != proto.StatusIdle || !sameTurnRow(now, c) {
		return
	}
	// Per-conversation fingerprints survive restart and compaction; never store reply text here.
	key := fmt.Sprintf("assistant.promise_check_seen.%x", sha256.Sum256([]byte(machine+"/"+sid)))
	seen := map[string]bool{}
	if _, err := s.store().Setting(ctx, key, &seen); err != nil {
		return
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	var fresh []string
	for _, p := range promises {
		h := fmt.Sprintf("%x", sha256.Sum256([]byte(p)))
		if !seen[h] {
			fresh = append(fresh, h)
		}
	}
	if len(fresh) == 0 {
		return
	}
	// Persist before queuing: a failed enqueue rolls back the receipt for a later retry.
	for _, h := range fresh {
		seen[h] = true
	}
	if err := s.store().PutSetting(ctx, key, seen); err != nil {
		return
	}
	_, err = s.queueRelayDurable(sid, relayMsg{From: "promise_check", FromTitle: "Persona", Tool: "promise_check", Text: prompts.RenderPromiseCheckReminder(string(s.lang(ctx))), At: time.Now().UTC()})
	if err != nil {
		for _, h := range fresh {
			delete(seen, h)
		}
		_ = s.store().PutSetting(ctx, key, seen)
		s.logf("promise check reminder: %v", err)
	}
}

// Quoted examples are source data, not the assistant's own commitment.
func promiseUnquoted(line string) string {
	var out strings.Builder
	var close rune
	for _, ch := range line {
		if close != 0 {
			if ch == close {
				close = 0
			}
			continue
		}
		switch ch {
		case '`', '"':
			close = ch
		case '“':
			close = '”'
		case '「':
			close = '」'
		case '『':
			close = '』'
		default:
			out.WriteRune(ch)
		}
	}
	return out.String()
}
