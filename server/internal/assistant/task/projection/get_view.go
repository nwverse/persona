package projection

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Task-get views. The default summary is what a supervisor needs to decide the next action; full keeps the complete
// notes and history for a deliberate read.
const (
	TaskGetSummary = "summary"
	TaskGetFull    = "full"
)

const (
	summaryBudgetBytes    = 9000 // Leave room below Antigravity's 9600-byte text block limit.
	summaryReleasedAgents = 3
	summaryNotesRunes     = 1600
	summaryNotesCut       = " … [truncated]"
	summaryProgressRunes  = 1200
	summaryStateRunes     = 800
)

// ReplyJSON marshals a task tool reply, preserving the handler's error before encoding.
func ReplyJSON(result any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(result)
	return string(raw), err
}

// TaskGetReply renders the detail already authorized for this caller. Only an explicit if_snapshot opts
// into conditional summaries. Full reads always return the original JSON.
func TaskGetReply(view string, ifSnapshot *string, now time.Time, reply any) (string, error) {
	raw, err := json.Marshal(reply)
	if err != nil {
		return "", err
	}
	switch strings.TrimSpace(view) {
	case TaskGetFull:
		return string(raw), nil
	case "", TaskGetSummary:
		compacted, err := compactTaskGet(raw, ifSnapshot, now)
		if err != nil {
			return "", err
		}
		return string(compacted), nil
	default:
		return "", fmt.Errorf("view must be %q or %q", TaskGetSummary, TaskGetFull)
	}
}

func compactTaskGet(raw []byte, ifSnapshot *string, now time.Time) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	root["view"] = TaskGetSummary

	task, _ := root["task"].(map[string]any)
	if task != nil {
		criteria, _ := root["criteria"].([]any)
		if id, _ := task["id"].(string); ifSnapshot != nil && id != "" && criteria != nil {
			if snapshot := taskSnapshot(raw, task, now); snapshot != "" {
				if *ifSnapshot == snapshot {
					return json.Marshal(map[string]any{"id": id, "snapshot": snapshot, "unchanged": true})
				}
				root["snapshot"] = snapshot
			}
		}
		deduplicateCriteria(task, criteria)
		for _, key := range []string{"done_reason", "cancelled_reason", "start_error", "result_report", "ask", "decision_review",
			"decision_later", "check", "delivery", "wait_state", "external_run", "start_failure", "retry_with"} {
			if value, present := task[key]; present {
				task[key] = clipJSONTree(value, summaryStateRunes)
			}
		}
		if brief, ok := task["brief"].(map[string]any); ok {
			delete(brief, "log") // the chronological scope log is the largest historical field
			if result, ok := brief["result"].(map[string]any); ok {
				for key, value := range result {
					if key != "criteria" {
						result[key] = clipJSONTree(value, summaryProgressRunes)
					}
				}
			}
		}
		if supervision, ok := task["supervision"].(map[string]any); ok {
			keepLastArrayItem(supervision, "reviews")
			// Preserve the last review and compare the original criteria, including evidence.
			for key, value := range supervision {
				if key != "reviews" && key != "criteria" && key != "done_when" {
					supervision[key] = clipJSONTree(value, summaryProgressRunes)
				}
			}
		}
		compactTaskAgents(task)
		delete(task, "images") // display URLs add bytes without helping supervision decisions
	}

	// These records are not in the current MCP detail reply, but trimming them here keeps the summary honest if the
	// handler starts attaching them again.
	keepLastArrayItems(root, "rounds", 5)
	keepLastArrayItems(root, "results", 5)
	keepLastArrayItems(root, "decisions", 10)
	keepLastArrayItems(root, "handoffs", 1)
	return marshalTaskSummary(root, task)
}

// Hash the entire visible detail before clipping, including evidence beyond the summary and caller-specific
// review permissions. A wake or deadline can pass without a write. Count elapsed boundaries for this exact
// payload, never the continuously moving clock.
func taskSnapshot(raw []byte, task map[string]any, now time.Time) string {
	brief, _ := task["brief"].(map[string]any)
	wait, _ := task["wait"].(map[string]any)
	state, _ := task["wait_state"].(map[string]any)
	supervision, _ := task["supervision"].(map[string]any)
	parked, _ := supervision["parked"].(map[string]any)
	var elapsed byte
	for _, value := range []any{task["due_at"], brief["due_at"], brief["estimate_due_at"], wait["wake_at"],
		wait["until"], state["until"], parked["until"], supervision["quiet_until"]} {
		if value == nil {
			continue
		}
		text, _ := value.(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil || now.IsZero() {
			return ""
		}
		if !now.Before(at) {
			elapsed++
		}
	}
	h := sha256.New()
	h.Write([]byte{elapsed})
	h.Write(raw)
	return "v1." + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Only drop exact copies. Structured rows may carry additional evidence, and a brief's original scope can
// differ from both the current labels and the ledger. Compare before trimming or clipping anything.
func deduplicateCriteria(task map[string]any, criteria []any) {
	if len(criteria) == 0 {
		return
	}
	brief, _ := task["brief"].(map[string]any)
	result, _ := brief["result"].(map[string]any)
	supervision, _ := task["supervision"].(map[string]any)
	for _, record := range []map[string]any{supervision, result} {
		if reflect.DeepEqual(record["criteria"], criteria) {
			delete(record, "criteria")
		}
	}
	labels := make([]any, 0, len(criteria))
	for _, item := range criteria {
		row, _ := item.(map[string]any)
		label, ok := row["criterion"].(string)
		if !ok || label == "" || row["state"] == "dropped" {
			return
		}
		labels = append(labels, label)
	}
	if reflect.DeepEqual(brief["criteria"], labels) {
		delete(brief, "criteria")
	}
	for _, record := range []map[string]any{brief, supervision} {
		if reflect.DeepEqual(record["done_when"], labels) {
			delete(record, "done_when")
		}
	}
}

// Keep live and failed starts outside the history quota. Release order can differ
// from link order, and a dismissal can be the last event for a binding.
func compactTaskAgents(task map[string]any) {
	agents, ok := task["agents"].([]any)
	if !ok {
		return
	}
	type release struct {
		index int
		at    time.Time
	}
	var history []release
	for i, agent := range agents {
		row, _ := agent.(map[string]any)
		if startError, _ := row["start_error"].(string); startError != "" || row["start_failure"] != nil {
			continue
		}
		released, _ := row["released_at"].(string)
		dismissed, _ := row["dismissed_at"].(string)
		if released == "" && dismissed == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, released)
		if dismissed != "" {
			when, _ := time.Parse(time.RFC3339Nano, dismissed)
			if when.After(at) {
				at = when
			}
		}
		history = append(history, release{i, at})
	}
	omit := make([]bool, len(agents))
	if count := len(history) - summaryReleasedAgents; count > 0 {
		// On equal timestamps, prefer later entries. Emit retained rows in input order.
		slices.SortStableFunc(history, func(a, b release) int { return a.at.Compare(b.at) })
		for _, old := range history[:count] {
			omit[old.index] = true
		}
		task["released_agents_omitted"] = count
	}
	kept := agents[:0]
	for i, agent := range agents {
		if omit[i] {
			continue
		}
		if row, ok := agent.(map[string]any); ok {
			clipJSONTree(row, summaryStateRunes)
		}
		kept = append(kept, agent)
	}
	task["agents"] = kept
}

// Use the encoded size, including JSON escaping. The budget is soft: the request,
// acceptance criteria and latest review can exceed it even on their own.
func marshalTaskSummary(root, task map[string]any) ([]byte, error) {
	var notes []rune
	if text, ok := task["notes"].(string); ok {
		text = strings.TrimSpace(text)
		notes = []rune(text)
		task["notes"] = text
		if len(notes) > summaryNotesRunes {
			task["notes"] = string(notes[:summaryNotesRunes]) + summaryNotesCut
		}
	}
	raw, err := json.Marshal(root)
	if err != nil || len(raw) <= summaryBudgetBytes {
		return raw, err
	}
	for _, limit := range []int{800, 400, 200, 0} {
		if len(raw) <= summaryBudgetBytes {
			break
		}
		if len(notes) <= limit {
			continue
		}
		if limit == 0 {
			task["notes"] = "[truncated; request view=full for notes]"
		} else {
			task["notes"] = string(notes[:limit]) + summaryNotesCut
		}
		shorter, err := json.Marshal(root)
		if err != nil {
			return nil, err
		}
		// Close to a rung, the marker can cost more than the text it replaces.
		if len(shorter) < len(raw) && (limit > 0 || len(shorter) <= summaryBudgetBytes) {
			raw = shorter
		}
	}
	return raw, err
}

func clipSummaryText(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	runes := []rune(text)
	return string(runes[:maxRunes]) + " … [truncated; request view=full for the complete text]"
}

// clipJSONTree bounds long prose inside current-state objects while leaving booleans, numbers, IDs and short status
// values untouched. Arrays keep all their entries here; only explicitly historical arrays are truncated by key.
func clipJSONTree(value any, maxRunes int) any {
	switch x := value.(type) {
	case string:
		return clipSummaryText(x, maxRunes)
	case []any:
		for i := range x {
			x[i] = clipJSONTree(x[i], maxRunes)
		}
	case map[string]any:
		for key, item := range x {
			x[key] = clipJSONTree(item, maxRunes)
		}
	}
	return value
}

func keepLastArrayItem(object map[string]any, key string) {
	keepLastArrayItems(object, key, 1)
}

func keepLastArrayItems(object map[string]any, key string, keep int) {
	items, ok := object[key].([]any)
	if !ok || len(items) <= keep {
		return
	}
	object[key] = items[len(items)-keep:]
}
