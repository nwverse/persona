package lists

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// todoCountsJSON is counts with every section, n in the ones named.
func todoCountsJSON(open, needsYou, inProgress int, sections map[string]int) string {
	c := assistantwire.TodoCounts{Open: open, NeedsYou: needsYou, InProgress: inProgress}
	for _, s := range assistantwire.TodoListSections {
		c.Sections.Add(s, sections[string(s)])
	}
	b, _ := json.Marshal(c)
	return string(b)
}

// sameJSONValue: a and b are the same JSON value, whatever the order of their members.
func sameJSONValue(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

func TestTodoReadContractAcrossManagers(t *testing.T) {
	const group = `"project_groups":[{"key":"release","todo_ids":[%q],"counts":{"total":1,"open":1,"needs_you":0}}]`
	answer := func(manager, todo, settings, count string) listAnswer {
		body := fmt.Sprintf(`{"todos":[{"id":%q}],"settings_revision":%q,"count_revision":%q,
			"todo_contract":{"version":1,"project_groups":true,"pending_decisions":true},
			"board":{"status_groups":[],"direction_groups":[],"sidebar_tree":[],%s,"pending_decisions":[{"todo_id":%q}]}}`,
			todo, settings, count, fmt.Sprintf(group, todo), todo)
		return listOf(manager, http.StatusOK, body)
	}
	first := answer("assistant", "todo_first", "first-settings", "first-counts")
	second := answer("m-example", "todo_second", "second-settings", "second-counts")
	type result struct {
		assistantwire.TodoReadMetadata
		CountRevision              string            `json:"count_revision"`
		CountRevisionsByManager    map[string]string `json:"count_revisions_by_manager"`
		SettingsRevisionsByManager map[string]string `json:"settings_revisions_by_manager"`
		Board                      struct {
			ProjectGroups []struct {
				TodoIds []wireids.TodoID    `json:"todo_ids"`
				Counts  struct{ Total int } `json:"counts"`
			} `json:"project_groups"`
			PendingDecisions []struct {
				TodoID wireids.TodoID `json:"todo_id"`
			} `json:"pending_decisions"`
		}
	}
	read := func(answers []listAnswer) result {
		t.Helper()
		w := httptest.NewRecorder()
		writeMergedSet(w, "todos", answers, todoListSums(answers))
		var out result
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := read([]listAnswer{first, second})
	if got.TodoContract == nil || !got.TodoContract.ProjectGroups || got.SettingsRevision != "first-settings" ||
		got.SettingsRevisionsByManager["m-example"] != "second-settings" || got.CountRevision != "" ||
		got.CountRevisionsByManager["m-example"] != "second-counts" {
		t.Fatalf("incorrect metadata: %+v", got)
	}
	if len(got.Board.ProjectGroups) != 1 || got.Board.ProjectGroups[0].Counts.Total != 2 ||
		!slices.Equal(got.Board.ProjectGroups[0].TodoIds, []wireids.TodoID{"todo_first", "todo_second"}) ||
		len(got.Board.PendingDecisions) != 2 {
		t.Fatalf("incorrect board merge: %+v", got.Board)
	}
	older := listOf("m-older", http.StatusOK, `{"todos":[],"board":{"status_groups":[],"direction_groups":[],"sidebar_tree":[]}}`)
	mixed := read([]listAnswer{first, older})
	if mixed.TodoContract != nil || mixed.Board.ProjectGroups != nil || mixed.Board.PendingDecisions != nil {
		t.Fatalf("mixed fleet advertised a partial contract: %+v", mixed)
	}
}

// The merge writes the added-up counts byte for byte, as decoding every answer and re-encoding the merge does, on every shape the scan meets.
func TestTodoCountsMergeMatchesDecoding(t *testing.T) {
	ca := todoCountsJSON(1, 1, 0, map[string]int{"needs_you": 1})
	cb := todoCountsJSON(2, 0, 2, map[string]int{"working": 1, "waiting": 1})
	for _, c := range []struct {
		name    string
		answers []listAnswer
	}{
		{"both", []listAnswer{listOf("assistant", 200, `{"todos":[{"id":"a"}],"counts":`+ca+`}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[{"id":"b"}]}`)}},
		{"the second only", []listAnswer{listOf("assistant", 200, `{"todos":[{"id":"a"}],"as_of":"t"}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[]}`)}},
		{"null counts", []listAnswer{listOf("assistant", 200, `{"todos":[{"id":"a"}],"counts":null}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[]}`)}},
		{"a failed default", []listAnswer{listOf("assistant", 503, `{"code":"assistant_offline","counts":`+ca+`}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[]}`)}},
		{"not an object", []listAnswer{listOf("assistant", 200, `[]`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":null}`)}},
		{"a list that is no array", []listAnswer{listOf("assistant", 200, `{"todos":{"id":"a"},"counts":`+ca+`}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[]}`)}},
		{"one needing decoding", []listAnswer{listOf("assistant", 200, `{"todos":[{"id":"a"}],"a":1,"a":2,"counts":`+ca+`}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[{"id":"b"}]}`)}},
		{"escaped counts key", []listAnswer{listOf("assistant", 200, `{"todos":[],"\u0063ounts":`+ca+`}`), listOf("m-b", 200, `{"counts":`+cb+`,"todos":[]}`)}},
		{"nobody", []listAnswer{listOf("assistant", 200, `{"todos":[{"id":"a"}],"z":"<&>"}`), listOf("m-b", 200, `{"todos":[{"id":"b"}]}`)}},
	} {
		got, want := httptest.NewRecorder(), httptest.NewRecorder()
		answers := cloneAnswers(c.answers)
		for i := range answers {
			if answers[i].ok() {
				(&State{}).noteTodoOwners(&answers[i]) // the merge's own scan, as mergeList takes it
			}
		}
		writeMergedSet(got, "todos", answers, todoListSums(answers))
		plain := cloneAnswers(c.answers)
		writeDecoded(want, "todos", plain, todoListSums(plain))
		sameResponse(t, c.name, got, want)
	}
	// What they add up to: one answer's counts as it sent them; two, key by key.
	sums := todoListSums([]listAnswer{listOf("assistant", 200, `{"todos":[],"counts":`+ca+`}`), listOf("m-b", 200, `{"todos":[],"counts":`+cb+`}`)})
	if got, want := string(sums["counts"]), todoCountsJSON(3, 1, 2, map[string]int{"needs_you": 1, "working": 1, "waiting": 1}); !sameJSONValue(got, want) {
		t.Fatalf("summed %s, want %s", got, want)
	}
	if got := string(todoListSums([]listAnswer{listOf("assistant", 200, `{"todos":[],"counts":`+ca+`}`)})["counts"]); got != ca {
		t.Fatalf("one manager's %s, want %s", got, ca)
	}
	// Members a newer manager adds, which this hub does not know: passed on as sent from one manager; from two, a number and a map added up, anything else the first's.
	newer := `{"open":1,"needs_you":1,"in_progress":0,"sections":{"needs_you":1,"later":2},"assistant_needs":3,"note":"a"}`
	if got := string(todoListSums([]listAnswer{listOf("assistant", 200, `{"todos":[],"counts":`+newer+`}`)})["counts"]); got != newer {
		t.Fatalf("one newer manager's %s, want %s", got, newer)
	}
	sums = todoListSums([]listAnswer{listOf("assistant", 200, `{"todos":[],"counts":`+newer+`}`),
		listOf("m-b", 200, `{"todos":[],"counts":{"open":2,"sections":{"later":1,"todo":2},"assistant_needs":4,"note":"b","x":1}}`)})
	if got, want := string(sums["counts"]), `{"open":3,"needs_you":1,"in_progress":0,"sections":{"needs_you":1,"later":3,"todo":2},"assistant_needs":7,"note":"a","x":1}`; !sameJSONValue(got, want) {
		t.Fatalf("two newer managers' %s, want %s", got, want)
	}
	sums = todoListSums([]listAnswer{
		listOf("assistant", 200, `{"todos":[],"closed_next_cursor":"ca","closed_has_more":true}`),
		listOf("m-b", 200, `{"todos":[],"closed_next_cursor":"cb","closed_has_more":true}`),
		listOf("m-c", 200, `{"todos":[]}`),
	})
	if got, want := string(sums["closed_cursors"]), `{"assistant":{"next_cursor":"ca","has_more":true},"m-b":{"next_cursor":"cb","has_more":true}}`; !sameJSONValue(got, want) {
		t.Fatalf("closed cursors %s, want %s", got, want)
	}
}
