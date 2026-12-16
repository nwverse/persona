package promisecheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type receiptStore interface {
	ApplyPromiseReceipts(context.Context, string, string, map[string]string, []string) error
	PromiseReceipts(context.Context, string) (int, []string, []string, error)
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// The logical conversation survives physical segment rotation.
func Recovery(ctx context.Context, store any, machine, session, lang string) string {
	st, ok := store.(receiptStore)
	if !ok || machine == "" || session == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	total, ids, labels, err := st.PromiseReceipts(ctx, digest(machine+"/"+session))
	if err != nil || total == 0 {
		return ""
	}
	return prompts.RenderPromiseRecovery(lang, total, ids, labels)
}

// A later successful write can reconcile an exact normalized item even when
// the reminder turn does not repeat the promise. Never spend a receipt on an
// unrelated write, or accept a one-off as proof of a recurring check.
func recordedItems(items []proto.Item) []string {
	var resolved []string
	calls := map[string][]string{}
	for _, it := range items {
		if it.ToolUseID == "" {
			continue
		}
		if it.Kind == proto.KindToolResult && !it.IsError {
			resolved = append(resolved, calls[it.ToolUseID]...)
			continue
		}
		if it.Kind != proto.KindToolUse {
			continue
		}
		name, input := toolCall(it)
		var a struct {
			Title, Prompt string
			Tasks         []struct{ Title string }
		}
		if json.Unmarshal(input, &a) != nil {
			continue
		}
		var titles []string
		switch name {
		case "task_create", "todo_create":
			titles = []string{a.Title}
		case "task_plan":
			for _, task := range a.Tasks {
				titles = append(titles, task.Title)
			}
		case "schedule_followup", "schedule_routine":
			titles = []string{a.Title, a.Prompt}
		default:
			continue
		}
		for _, title := range titles {
			key := strings.ToLower(strings.Join(strings.Fields(title), " "))
			if key == "" {
				continue
			}
			if want := cadence(key); want != "" && (name != "schedule_followup" && name != "schedule_routine" || !matchesSchedule(name, input, key)) {
				continue
			}
			calls[it.ToolUseID] = append(calls[it.ToolUseID], digest(key), digest("list\x00"+key))
		}
	}
	return resolved
}

type turnCheck struct {
	list, single, resolved []string
	labels                 map[string]string
	recorded               int
}

func unseen(ids []string, seen map[string]bool) []string {
	var fresh []string
	for _, id := range ids {
		if !seen[id] {
			fresh = append(fresh, id)
		}
	}
	return fresh
}

func evaluateTurn(reply string, items []proto.Item) turnCheck {
	c := turnCheck{labels: map[string]string{}, resolved: recordedItems(items)}
	if reminderTurn(items) {
		return c
	}
	list := listPromises(reply)
	if len(list) >= 2 {
		c.recorded = actionCount(items, true)
		for _, item := range list {
			h := digest("list\x00" + item)
			c.list = append(c.list, h)
			if c.recorded >= len(list) {
				c.resolved = append(c.resolved, h)
			} else {
				c.labels[h] = "follow-up"
			}
		}
		// Keep exact matches outside the estimated uncovered tail.
		exact := make(map[string]bool, len(c.resolved))
		for _, h := range c.resolved {
			exact[h] = true
		}
		slices.SortStableFunc(c.list, func(a, b string) int {
			if exact[a] == exact[b] {
				return 0
			}
			if exact[a] {
				return -1
			}
			return 1
		})
	}
	// An independent cadence sentence can follow a fully covered checklist.
	action := promiseActionInTurn(items)
	for _, p := range untrackedPromises(reply) {
		label := actionLabel(p)
		if len(c.list) > 0 && label == "follow-up" {
			continue
		}
		covered := action
		if label != "follow-up" {
			covered = scheduled(items, p)
		}
		h := digest(p)
		if covered {
			c.resolved = append(c.resolved, h)
			continue
		}
		c.single = append(c.single, h)
		c.labels[h] = label
	}
	return c
}
