package projection

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTaskGetSummaryKeepsDecisionsAndDropsHistory(t *testing.T) {
	notes := strings.Repeat("long task note ", 800)
	full := map[string]any{
		"task": map[string]any{
			"id":    "todo-example",
			"phase": "running",
			"stage": "verify",
			"notes": notes,
			"brief": map[string]any{
				"criteria": []any{"tests pass", "draft PR open"},
				"log":      []any{map[string]any{"at": "2026-01-01", "text": strings.Repeat("history ", 500)}},
			},
			"supervision": map[string]any{
				"state":     "review",
				"round":     float64(3),
				"done_when": []any{"criterion one"},
				"reviews": []any{
					map[string]any{"verdict": "changes", "body": strings.Repeat("old review ", 300)},
					map[string]any{"verdict": "pass", "body": "latest progress summary"},
				},
			},
			"wait_state": map[string]any{"kind": "external", "summary": "waiting for CI"},
			"images":     []any{map[string]any{"url": "/api/v1/tasks/id/images/one"}},
		},
		"criteria": []any{
			map[string]any{"criterion": "tests pass", "state": "met", "evidence": strings.Repeat("evidence ", 300)},
			map[string]any{"criterion": "draft PR open", "state": "unchecked"},
		},
		"links": []any{map[string]any{"url": "https://example.invalid/pr/1", "title": "Delivery PR"}},
	}

	out, err := TaskGetReply("", nil, time.Time{}, full)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) >= len(notes)/2 {
		t.Fatalf("summary is still large: %d bytes", len(out))
	}
	var got struct {
		View string `json:"view"`
		Task struct {
			Phase string `json:"phase"`
			Stage string `json:"stage"`
			Notes string `json:"notes"`
			Brief struct {
				Log json.RawMessage `json:"log"`
			} `json:"brief"`
			Supervision struct {
				Reviews []map[string]any `json:"reviews"`
			} `json:"supervision"`
			Images json.RawMessage `json:"images"`
		} `json:"task"`
		Criteria []struct {
			State    string `json:"state"`
			Evidence string `json:"evidence"`
		} `json:"criteria"`
		Links []map[string]any `json:"links"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.View != TaskGetSummary || got.Task.Phase != "running" || got.Task.Stage != "verify" {
		t.Fatalf("summary lost current state: %+v", got)
	}
	if !strings.Contains(got.Task.Notes, "truncated") || len([]rune(got.Task.Notes)) > summaryNotesRunes+80 {
		t.Fatalf("notes were not bounded: %d runes", len([]rune(got.Task.Notes)))
	}
	if len(got.Task.Brief.Log) != 0 || len(got.Task.Images) != 0 {
		t.Fatalf("bulky history/images retained: log=%s images=%s", got.Task.Brief.Log, got.Task.Images)
	}
	if len(got.Task.Supervision.Reviews) != 1 || got.Task.Supervision.Reviews[0]["verdict"] != "pass" {
		t.Fatalf("latest review not retained: %+v", got.Task.Supervision.Reviews)
	}
	if len(got.Criteria) != 2 || got.Criteria[0].State != "met" || got.Criteria[1].State != "unchecked" {
		t.Fatalf("criterion states lost: %+v", got.Criteria)
	}
	if got.Criteria[0].Evidence != strings.Repeat("evidence ", 300) {
		t.Fatal("criterion evidence changed")
	}
	if len(got.Links) != 1 || got.Links[0]["title"] != "Delivery PR" {
		t.Fatalf("key links lost: %+v", got.Links)
	}

	complete, err := TaskGetReply(TaskGetFull, nil, time.Time{}, full)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(complete, notes) || !strings.Contains(complete, `"log"`) {
		t.Fatal("full view did not preserve notes and history")
	}
	if _, err := TaskGetReply("verbose", nil, time.Time{}, full); err == nil {
		t.Fatal("unknown view must be rejected")
	}
}

func readTaskSummary(t *testing.T, input any) (map[string]any, int) {
	t.Helper()
	raw, err := TaskGetReply("", nil, time.Time{}, input)
	if err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatal(err)
	}
	return summary, len(raw)
}

func TestTaskGetSummaryKeepsLiveFailedAndRecentAgents(t *testing.T) {
	agents := []any{
		map[string]any{"session_id": "recent", "released_at": "2026-01-01T01:00:00-03:00"},
		map[string]any{"session_id": "live"},
		map[string]any{"session_id": "old", "released_at": "2026-01-01T02:00:00Z"},
		map[string]any{"session_id": "failed", "start_error": "launch failed", "released_at": "2026-01-01T00:00:00Z"},
		map[string]any{"session_id": "dismissed", "dismissed_at": "2026-01-01T03:00:00.001Z"},
		map[string]any{"session_id": "active", "released_at": nil, "dismissed_at": nil},
		map[string]any{"session_id": "both", "released_at": "2026-01-01T01:00:00Z", "dismissed_at": "2026-01-01T05:00:00Z"},
		map[string]any{"session_id": "older", "released_at": "2026-01-01T03:00:00Z"},
	}
	input := map[string]any{"task": map[string]any{"agents": agents}}
	summary, _ := readTaskSummary(t, input)
	task := summary["task"].(map[string]any)
	want := []any{agents[0], agents[1], agents[3], agents[4], agents[5], agents[6]}
	if !reflect.DeepEqual(task["agents"], want) || task["released_agents_omitted"] != float64(2) {
		t.Fatalf("wrong agents or omission count: %v", task)
	}
	full, err := TaskGetReply(TaskGetFull, nil, time.Time{}, input)
	original, _ := json.Marshal(input)
	if err != nil || full != string(original) {
		t.Fatalf("full changed: %v", err)
	}
}

func TestTaskGetSummaryBudgetStages(t *testing.T) {
	for _, tc := range []struct {
		size, keep int
	}{
		{9000, 1600},
		{9001, 1600},
		{10000, 800},
		{12500, 400},
		{13800, 200},
		{14200, 0},
	} {
		t.Run(fmt.Sprint(tc.size), func(t *testing.T) {
			criteria := []any{map[string]any{"criterion": "verify", "state": "met", "evidence": strings.Repeat("证", 200)}}
			request := map[string]any{"text": "<&>\n"}
			task := map[string]any{
				"notes":       strings.Repeat("记", 1600),
				"brief":       map[string]any{"request": request},
				"supervision": map[string]any{"criteria": criteria},
			}
			input := map[string]any{"task": task, "criteria": criteria, "view": TaskGetSummary}
			// Include the view label and escaping in the exact pre-shrink size.
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			request["text"] = request["text"].(string) + strings.Repeat("x", tc.size-len(raw))
			delete(input, "view")
			summary, size := readTaskSummary(t, input)
			got := summary["task"].(map[string]any)
			if _, present := got["supervision"].(map[string]any)["criteria"]; present {
				t.Fatal("summary repeated the root criteria")
			}
			want := strings.Repeat("记", tc.keep)
			if tc.keep == 0 {
				want = "[truncated; request view=full for notes]"
			} else if tc.keep < 1600 {
				want += " … [truncated]"
			}
			if got["notes"] != want || size > 9000 {
				t.Fatalf("expected %d note runes, got %d bytes overall", tc.keep, size)
			}
			if !reflect.DeepEqual(summary["criteria"], criteria) || !reflect.DeepEqual(got["brief"], task["brief"]) {
				t.Fatal("request or root criteria changed")
			}
		})
	}
}

func TestTaskGetSummaryPreservesOversizedDecisionFields(t *testing.T) {
	proof := strings.Repeat("核", 1300)
	notes := strings.Repeat("n", 201) // the truncation marker would make this longer
	criteria := []any{map[string]any{"state": "met", "evidence": proof, "change": "  " + proof}}
	nested := []any{map[string]any{"state": "met", "evidence": proof + "!", "change": "  " + proof}}
	latest := map[string]any{"verdict": "rework", "note": "  " + proof + "\n"}
	supervision := map[string]any{"criteria": nested, "reviews": []any{map[string]any{"verdict": "old"}, latest}}
	brief := map[string]any{"request": map[string]any{"text": "  " + proof + "\n"}}
	review := map[string]any{"here": false, "next": proof}
	input := map[string]any{
		"task":     map[string]any{"brief": brief, "supervision": supervision, "notes": notes},
		"criteria": criteria, "review": review,
	}
	summary, _ := readTaskSummary(t, input)
	task := summary["task"].(map[string]any)
	got := task["supervision"].(map[string]any)
	if !reflect.DeepEqual(got["criteria"], nested) || !reflect.DeepEqual(got["reviews"], []any{latest}) {
		t.Fatal("distinct evidence or latest review lost")
	}
	if !reflect.DeepEqual(task["brief"], brief) || !reflect.DeepEqual(summary["criteria"], criteria) ||
		!reflect.DeepEqual(summary["review"], review) || task["notes"] != notes {
		t.Fatal("oversized summary damaged protected fields or short notes")
	}
}

func TestTaskGetSummaryFitsProxyAfterLongHistory(t *testing.T) {
	request := map[string]any{"text": strings.Repeat("原话", 900)}
	criteria := []any{map[string]any{"criterion": "check", "state": "met", "evidence": strings.Repeat("证", 500)}}
	latest := map[string]any{"verdict": "accepted", "note": "checked"}
	for _, count := range []int{1, 20, 80} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			agents := []any{map[string]any{"session_id": "live"}}
			for i := range count {
				agents = append(agents, map[string]any{"session_id": fmt.Sprint(i), "released_at": "2026-01-01T00:00:00Z"})
			}
			task := map[string]any{
				"agents": agents, "notes": strings.Repeat("记", 3000),
				"brief":       map[string]any{"request": request},
				"supervision": map[string]any{"criteria": criteria, "reviews": []any{latest}},
			}
			summary, size := readTaskSummary(t, map[string]any{"task": task, "criteria": criteria})
			got := summary["task"].(map[string]any)
			if size > 9600 || !reflect.DeepEqual(got["brief"], task["brief"]) || !reflect.DeepEqual(summary["criteria"], criteria) {
				t.Fatalf("summary lost decision data or exceeded the proxy limit (%d bytes)", size)
			}
			want := append([]any{agents[0]}, agents[max(1, len(agents)-3):]...)
			if !reflect.DeepEqual(got["agents"], want) {
				t.Fatalf("wrong agents at tied release times: %v", got["agents"])
			}
			omitted, present := got["released_agents_omitted"]
			if present != (count > 3) || present && omitted != float64(count-3) {
				t.Fatalf("unexpected omitted count: %v", omitted)
			}
			if !reflect.DeepEqual(got["supervision"], map[string]any{"reviews": []any{latest}}) {
				t.Fatal("expected only the latest review after deduplication")
			}
		})
	}
}

func TestTaskGetSummaryRepeatedCriteria(t *testing.T) {
	labels := []string{"Build the sample", "Check the output", "Publish the report"}
	var criteria []any
	for _, label := range labels {
		criteria = append(criteria, map[string]any{"criterion": label, "state": "met", "evidence": strings.Repeat("proof ", 40)})
	}
	brief := map[string]any{"criteria": labels, "done_when": labels, "request": map[string]any{"text": strings.Repeat("scope ", 100)}}
	supervision := map[string]any{"criteria": criteria, "done_when": labels, "progress": map[string]any{"text": "Ready for review"}}
	task := map[string]any{"id": "sample", "title": "Sample", "phase": "idle", "notes": strings.Repeat("note ", 200), "brief": brief, "supervision": supervision}
	input := map[string]any{"task": task, "criteria": criteria, "review": map[string]any{"here": true}}
	summary, size := readTaskSummary(t, input)
	full, err := TaskGetReply(TaskGetFull, nil, time.Time{}, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := summary["snapshot"]; present || !reflect.DeepEqual(summary["criteria"], criteria) {
		t.Fatal("unexpected conditional fields or missing canonical evidence")
	}
	got := summary["task"].(map[string]any)
	for _, key := range []string{"brief", "supervision"} {
		row := got[key].(map[string]any)
		if row["criteria"] != nil || row["done_when"] != nil {
			t.Fatalf("%s repeats the root criteria", key)
		}
	}
	read := func(view string, token *string) string {
		t.Helper()
		raw, err := TaskGetReply(view, token, time.Time{}, input)
		if err != nil || !json.Valid([]byte(raw)) {
			t.Fatalf("invalid reply %q: %v", raw, err)
		}
		return raw
	}
	token := ""
	first := read("", &token)
	var receipt struct{ Snapshot string }
	if err := json.Unmarshal([]byte(first), &receipt); err != nil || receipt.Snapshot == "" {
		t.Fatalf("missing snapshot: %s", first)
	}
	token = receipt.Snapshot
	same := read("", &token)
	if same != fmt.Sprintf(`{"id":"sample","snapshot":%q,"unchanged":true}`, token) {
		t.Fatalf("unchanged = %s", same)
	}
	if read(TaskGetFull, &token) != full {
		t.Fatal("conditional read changed full")
	}
	batch, err := TaskGet(json.RawMessage(`{"ids":["sample"]}`), func(json.RawMessage) (string, error) {
		return read("", nil), nil
	})
	if err != nil || strings.Contains(batch, "snapshot") {
		t.Fatalf("batch: %s %v", batch, err)
	}
	t.Logf("full=%d summary=%d ids=%d conditional=%d unchanged=%d", len(full), size, len(batch), len(first), len(same))

	brief["done_when"] = []string{"Original scope"}
	proof := strings.Repeat("distinct", 180)
	brief["result"] = map[string]any{"criteria": []any{map[string]any{"criterion": labels[0], "evidence": proof}}}
	supervision["done_when"] = []string{labels[1], labels[0], labels[2]}
	changed := read("", nil)
	if !strings.Contains(changed, proof) || !strings.Contains(changed, "Original scope") ||
		!strings.Contains(changed, `"done_when":["Check the output","Build the sample"`) {
		t.Fatal("distinct evidence or scope lost")
	}
}

func TestTaskGetSnapshotTracksVisibleChanges(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	brief := map[string]any{"due_at": now.Add(time.Hour)}
	progress := map[string]any{"text": strings.Repeat("x", summaryProgressRunes)}
	supervision := map[string]any{"progress": progress}
	task := map[string]any{"id": "sample", "phase": "waiting", "brief": brief, "supervision": supervision}
	input := map[string]any{"task": task, "criteria": []any{}, "review": ReviewStateOf("a", true, false)}
	read := func(token string) string {
		t.Helper()
		raw, err := TaskGetReply("", &token, now, input)
		var out struct {
			Task      json.RawMessage
			Snapshot  string
			Unchanged bool
		}
		if err != nil || json.Unmarshal([]byte(raw), &out) != nil || out.Unchanged || out.Task == nil || out.Snapshot == token {
			t.Fatalf("expected fresh detail: %s %v", raw, err)
		}
		return out.Snapshot
	}
	token := read("")
	for _, change := range []func(){
		func() { now = now.Add(time.Hour) },
		func() { brief["overdue_at"] = now },
		func() { brief["estimate_due_told_at"] = now },
		func() { task["wait_state"] = map[string]any{"reason": "new target"} },
		func() { progress["evidence"] = []string{"new proof"} },
		func() { progress["text"] = strings.Repeat("x", summaryProgressRunes) + "a" },
		func() { progress["text"] = strings.Repeat("x", summaryProgressRunes) + "b" },
		func() { supervision["criteria"] = []any{map[string]any{"return_pending": true}} },
		func() { input["review"] = ReviewStateOf("a", true, true) },
		func() { input["review"] = ReviewStateOf("a", false, true) },
		func() { input["links"] = []any{map[string]any{"label": "delivery"}} },
		func() { task["start_error"] = "failed to start" },
	} {
		change()
		token = read(token)
	}
	brief["due_at"] = "unknown"
	if read(token) != "" {
		t.Fatal("unreliable deadline issued a snapshot")
	}
}
