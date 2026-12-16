package promisecheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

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
			if want := cadence(key); want != "" && (name != "schedule_followup" && name != "schedule_routine" || !matchesSchedule(name, input, want)) {
				continue
			}
			calls[it.ToolUseID] = append(calls[it.ToolUseID], digest(key), digest("list\x00"+key))
		}
	}
	return resolved
}
